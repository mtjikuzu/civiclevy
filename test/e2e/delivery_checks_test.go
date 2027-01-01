package e2e

import (
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/delivery"
)

// Run a real journey in a child test process so its failure, including failures
// from Cleanup, is observable without replacing testing.T with a test double.
func TestHarnessRejectsDeliveryFailure(t *testing.T) {
	t.Parallel()
	const scenario = "CIVICLEVY_TEST_DELIVERY_FAILURE"
	if which := os.Getenv(scenario); which != "" {
		runBrokenDelivery(t, which)
		return
	}
	for which, want := range map[string]string{
		"step":       "delivery result",
		"background": "background delivery",
		"frozen":     "pending",
		"exhausted":  "dead_lettered",
	} {
		t.Run(which, func(t *testing.T) {
			t.Parallel()
			binary, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(t.Context(), binary, "-test.run=^TestHarnessRejectsDeliveryFailure$")
			cmd.Env = append(os.Environ(), scenario+"="+which)
			out, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(string(out), want) || !strings.Contains(string(out), "evt-") ||
				!strings.Contains(string(out), "local") || !strings.Contains(string(out), "reject_delivery") {
				t.Fatalf("journey should fail with %s and the receiver error, got %v: %s", want, err, out)
			}
		})
	}
}

func runBrokenDelivery(t *testing.T, which string) {
	t.Helper()
	mode := deliveryStepped
	if which == "background" {
		mode = deliveryBackground
	}
	a := startAppWithDelivery(t, newTestDatabase(t, "broken").url, nil, mode, nil)
	execAsOwner(t, a, `ALTER TABLE registry.delivery_receiver_dedup ADD CONSTRAINT reject_delivery
  CHECK (receiver <> 'local' OR event_type <> 'io.civiclevy.registry.registration_completed')`)
	registerAndApproveTaxpayer(t, a, registrationSetup{})
	if which == "background" {
		recoverBackgroundDelivery(t, a)
		return
	}
	if which == "step" {
		jp09Drain(t, a)
		return
	}
	for attempt := 1; attempt <= delivery.DefaultConfig().MaxAttempts; attempt++ {
		result := a.runDispatchPass(t)
		if attempt == delivery.DefaultConfig().MaxAttempts {
			if result.DeadLettered != 1 || result.Failed != 0 {
				t.Fatalf("expected exhaustion, got %+v", result)
			}
			break
		}
		if result.Failed != 1 || result.DeadLettered != 0 {
			t.Fatalf("expected receiver failure, got %+v", result)
		}
		deadline := injectedRetry(t, a, result)
		if which == "frozen" {
			break
		}
		a.clock.Set(deadline)
	}
	a.dispatchPass(t) // No new failures at the frozen instant or after exhaustion.
}

func injectedRetry(t *testing.T, a *app, result delivery.Result) time.Time {
	t.Helper()
	for _, out := range result.Deliveries {
		if out.Outcome != delivery.OutcomeFailed {
			continue
		}
		if out.Destination != "local" || !strings.Contains(out.Error, "reject_delivery") {
			t.Fatalf("unexpected failure: %+v", out)
		}
		return a.retryDeadline(t, out)
	}
	t.Fatal("missing injected failure")
	return time.Time{}
}

func recoverBackgroundDelivery(t *testing.T, a *app) {
	t.Helper()
	journeyWait(t, "the background receiver to fail", func() (bool, error) {
		return readJSONCount(t, a.store, `SELECT count(*) FROM event_delivery WHERE destination='local' AND last_error LIKE '%reject_delivery%'`) > 0, nil
	})
	execAsOwner(t, a, `ALTER TABLE registry.delivery_receiver_dedup DROP CONSTRAINT reject_delivery`)
	var deadline time.Time
	if err := a.store.QueryRow(t.Context(), `SELECT max(next_attempt_at) FROM event_delivery WHERE last_error LIKE '%reject_delivery%'`).Scan(&deadline); err != nil {
		t.Fatal(err)
	}
	a.clock.Set(deadline)
	journeyWait(t, "background acknowledgement", func() (bool, error) {
		return readJSONCount(t, a.store, `SELECT count(*) FROM event_delivery WHERE destination='local' AND attempts=2 AND state='acknowledged'`) > 0, nil
	})
}
