package delivery

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestDeliveryConfig(t *testing.T) {
	t.Parallel()
	assertDefaultDeliveryConfig(t)
	assertRetryDelayConfig(t)
	assertConfigFromEnv(t)
}

func assertDefaultDeliveryConfig(t *testing.T) {
	t.Helper()
	def := DefaultConfig()
	requireEqual(t, "default attempts", def.MaxAttempts, 3)
	requireEqual(t, "default retry base", def.RetryBase, time.Minute)
	requireEqual(t, "default retry max", def.RetryMax, 15*time.Minute)
	requireEqual(t, "default lease", def.LeaseDuration, 30*time.Second)
	requireEqual(t, "default poll", def.PollInterval, time.Second)
	normalized := (Config{}).normalized()
	requireEqual(t, "normalized attempts", normalized.MaxAttempts, 3)
	requireEqual(t, "normalized retry base", normalized.RetryBase, time.Minute)
	requireEqual(t, "normalized lease", normalized.LeaseDuration, 30*time.Second)
	requireEqual(t, "normalized poll", normalized.PollInterval, time.Second)
}

func assertRetryDelayConfig(t *testing.T) {
	t.Helper()
	base := Config{RetryBase: 10 * time.Second}
	capped := Config{RetryBase: 10 * time.Second, RetryMax: 25 * time.Second}
	overflowBase := Config{RetryBase: time.Duration(math.MaxInt64/2 + 1)}
	overflowCapped := Config{RetryBase: time.Duration(math.MaxInt64/2 + 1), RetryMax: time.Duration(math.MaxInt64)}
	checks := []struct {
		name string
		cfg  Config
		n    int
		want time.Duration
	}{
		{"retry 0", base, 0, 10 * time.Second},
		{"retry 1", base, 1, 10 * time.Second},
		{"retry 2", base, 2, 20 * time.Second},
		{"retry 3", base, 3, 40 * time.Second},
		{"capped 2", capped, 2, 20 * time.Second},
		{"capped 3", capped, 3, 25 * time.Second},
		{"capped 10", capped, 10, 25 * time.Second},
		{"overflow", overflowBase, 2, overflowBase.RetryBase},
		{"overflow capped", overflowCapped, 2, overflowCapped.RetryMax},
	}
	for _, check := range checks {
		requireEqual(t, check.name, check.cfg.RetryDelay(check.n), check.want)
	}
}

func assertConfigFromEnv(t *testing.T) {
	t.Helper()
	cfg, err := ConfigFromEnv(nil)
	requireNoError(t, "ConfigFromEnv(nil)", err)
	requireEqual(t, "ConfigFromEnv(nil)", cfg, DefaultConfig())
	assertConfigFromEnvOverrides(t)
	assertConfigFromEnvZeroCap(t)
	assertConfigFromEnvInvalid(t)
}

func assertConfigFromEnvOverrides(t *testing.T) {
	t.Helper()
	values := map[string]string{
		"CIVICLEVY_DELIVERY_MAX_ATTEMPTS":   "5",
		"CIVICLEVY_DELIVERY_RETRY_BASE":     "2s",
		"CIVICLEVY_DELIVERY_RETRY_MAX":      "20s",
		"CIVICLEVY_DELIVERY_LEASE_DURATION": "3s",
		"CIVICLEVY_DELIVERY_POLL_INTERVAL":  "4s",
	}
	cfg, err := ConfigFromEnv(func(key string) string { return values[key] })
	requireNoError(t, "ConfigFromEnv overrides", err)
	requireEqual(t, "override attempts", cfg.MaxAttempts, 5)
	requireEqual(t, "override retry base", cfg.RetryBase, 2*time.Second)
	requireEqual(t, "override retry max", cfg.RetryMax, 20*time.Second)
	requireEqual(t, "override lease", cfg.LeaseDuration, 3*time.Second)
	requireEqual(t, "override poll", cfg.PollInterval, 4*time.Second)
}

func assertConfigFromEnvZeroCap(t *testing.T) {
	t.Helper()
	zeroCap, err := ConfigFromEnv(func(key string) string {
		if key == "CIVICLEVY_DELIVERY_RETRY_MAX" {
			return "0s"
		}
		return ""
	})
	requireNoError(t, "zero retry max", err)
	requireEqual(t, "zero retry max", zeroCap.RetryMax, time.Duration(0))
}

func assertConfigFromEnvInvalid(t *testing.T) {
	t.Helper()
	invalid := []struct {
		name string
		env  map[string]string
	}{
		{name: "max attempts", env: map[string]string{"CIVICLEVY_DELIVERY_MAX_ATTEMPTS": "0"}},
		{name: "max attempts parse", env: map[string]string{"CIVICLEVY_DELIVERY_MAX_ATTEMPTS": "many"}},
		{name: "retry base", env: map[string]string{"CIVICLEVY_DELIVERY_RETRY_BASE": "bad"}},
		{name: "retry base zero", env: map[string]string{"CIVICLEVY_DELIVERY_RETRY_BASE": "0s"}},
		{name: "retry max", env: map[string]string{"CIVICLEVY_DELIVERY_RETRY_MAX": "bad"}},
		{name: "retry max negative", env: map[string]string{"CIVICLEVY_DELIVERY_RETRY_MAX": "-1s"}},
		{name: "lease duration", env: map[string]string{"CIVICLEVY_DELIVERY_LEASE_DURATION": "0s"}},
		{name: "poll interval", env: map[string]string{"CIVICLEVY_DELIVERY_POLL_INTERVAL": "bad"}},
		{name: "retry max below base", env: map[string]string{
			"CIVICLEVY_DELIVERY_RETRY_BASE": "30s", "CIVICLEVY_DELIVERY_RETRY_MAX": "10s"}},
	}
	for _, tt := range invalid {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := ConfigFromEnv(func(key string) string { return tt.env[key] })
			requireTrue(t, "ConfigFromEnv("+tt.name+") = nil error", err != nil)
		})
	}
}

func TestLocalReceiverApplyRollbackAndDuplicate(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	c := newTestClock(testInstant)
	event := commitEvent(t, st, transition("receiver-subject", "application_submitted", "draft", "submitted"))

	applyCalls := 0
	fail := true
	receiver := NewLocalReceiver(st, c, WithApply(func(context.Context, pgx.Tx, string, outbox.Event) error {
		applyCalls++
		if fail {
			return errors.New("apply failed")
		}
		return nil
	}))
	if err := receiver.Receive(t.Context(), "local", event); err == nil ||
		!strings.Contains(err.Error(), "apply failed") {
		t.Fatalf("Receive with failing apply = %v, want apply error", err)
	}
	if applyCalls != 1 {
		t.Fatalf("apply calls after failure = %d, want 1", applyCalls)
	}
	if got := scalarCount(t, st,
		`SELECT count(*) FROM delivery_receiver_dedup WHERE receiver = 'local' AND event_id = $1`,
		event.ID); got != 0 {
		t.Fatalf("dedup rows after rollback = %d, want 0", got)
	}
	fail = false
	if err := receiver.Receive(t.Context(), "local", event); err != nil {
		t.Fatalf("Receive after apply fixed: %v", err)
	}
	if applyCalls != 2 {
		t.Fatalf("apply calls after success = %d, want 2", applyCalls)
	}
	if err := receiver.Receive(t.Context(), "local", event); err != nil {
		t.Fatalf("duplicate Receive: %v", err)
	}
	if applyCalls != 2 {
		t.Fatalf("apply calls after duplicate = %d, want 2", applyCalls)
	}

	fallbackEvent := commitEvent(t, st, transition("fallback-subject", "application_submitted", "draft", "submitted"))
	fallback := NewLocalReceiver(st, c, WithReceiverName("fallback"),
		WithApply(func(context.Context, pgx.Tx, string, outbox.Event) error { return nil }))
	if err := fallback.Receive(t.Context(), "", fallbackEvent); err != nil {
		t.Fatalf("fallback receiver Receive: %v", err)
	}
	if got := scalarCount(t, st,
		`SELECT count(*) FROM delivery_receiver_dedup WHERE receiver = 'fallback' AND event_id = $1`,
		fallbackEvent.ID); got != 1 {
		t.Fatalf("fallback dedup rows = %d, want 1", got)
	}
	if err := fallback.Receive(t.Context(), "local", outbox.Event{}); err == nil {
		t.Fatal("Receive without event id = nil, want error")
	}
	if err := NewLocalReceiver(nil, c).Receive(t.Context(), "local", event); err == nil {
		t.Fatal("Receive without store = nil, want error")
	}
	if err := (ReceiverSender{}).Send(t.Context(), "local", event); err == nil {
		t.Fatal("ReceiverSender without receiver = nil, want error")
	}
}

func TestQueriesOnEmptyStore(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	c := newTestClock(testInstant)
	dispatcher := NewDispatcher(st, c, testConfig(), testRegistry(t, map[string]Sender{}))
	if _, found, err := dispatcher.Delivery(t.Context(), "local", "missing"); err != nil || found {
		t.Fatalf("missing delivery found=%v err=%v", found, err)
	}
	if rows, err := dispatcher.ListDeliveries(t.Context(), "local"); err != nil || len(rows) != 0 {
		t.Fatalf("empty deliveries = %+v err=%v", rows, err)
	}
	if rows, err := dispatcher.Attempts(t.Context(), "local", "missing"); err != nil || len(rows) != 0 {
		t.Fatalf("empty attempts = %+v err=%v", rows, err)
	}
	if rows, err := dispatcher.ListDeadLetters(t.Context(), ""); err != nil || len(rows) != 0 {
		t.Fatalf("empty dead letters = %+v err=%v", rows, err)
	}
	if _, found, err := dispatcher.LookupDeadLetter(t.Context(), "local", "missing"); err != nil || found {
		t.Fatalf("missing dead letter found=%v err=%v", found, err)
	}
	if requeued, err := dispatcher.RequeueDeadLetter(t.Context(), "local", "missing"); err != nil || requeued {
		t.Fatalf("missing requeue = %v err=%v", requeued, err)
	}
	result, err := dispatcher.DispatchDue(t.Context())
	if err != nil || len(result.Deliveries) != 0 {
		t.Fatalf("no-destination DispatchDue = %+v err=%v", result, err)
	}
}

func TestQueriesAndDispatcherWithoutStore(t *testing.T) {
	t.Parallel()
	c := newTestClock(testInstant)
	broken := NewDispatcher(nil, c, testConfig(), testRegistry(t, map[string]Sender{"local": SenderFunc(
		func(context.Context, string, outbox.Event) error { return nil })}))
	if _, err := broken.DispatchDue(t.Context()); err == nil {
		t.Fatal("DispatchDue without store = nil, want error")
	}
	if _, _, err := broken.Delivery(t.Context(), "local", "x"); err == nil {
		t.Fatal("Delivery without store = nil, want error")
	}
	if _, err := broken.ListDeliveries(t.Context(), ""); err == nil {
		t.Fatal("ListDeliveries without store = nil, want error")
	}
	if _, err := broken.Attempts(t.Context(), "local", "x"); err == nil {
		t.Fatal("Attempts without store = nil, want error")
	}
	if _, err := broken.ListDeadLetters(t.Context(), ""); err == nil {
		t.Fatal("ListDeadLetters without store = nil, want error")
	}
	if _, _, err := broken.LookupDeadLetter(t.Context(), "local", "x"); err == nil {
		t.Fatal("LookupDeadLetter without store = nil, want error")
	}
	if _, err := broken.RequeueDeadLetter(t.Context(), "local", "x"); err == nil {
		t.Fatal("RequeueDeadLetter without store = nil, want error")
	}
}

func TestNilSenderRecordsFailureAndLogs(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	c := newTestClock(testInstant)
	event := commitEvent(t, st, transition("nil-sender-subject", "application_submitted", "draft", "submitted"))
	var logs bytes.Buffer
	dispatcher := NewDispatcher(st, c, testConfig(), testRegistry(t, map[string]Sender{"broken": nil}),
		WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	result, err := dispatcher.DispatchDue(t.Context())
	if err != nil || result.Failed != 1 {
		t.Fatalf("nil sender dispatch result=%+v err=%v", result, err)
	}
	record, found, err := dispatcher.Delivery(t.Context(), "broken", event.ID)
	if err != nil || !found || record.State != StatePending ||
		!strings.Contains(record.LastError, "sender unavailable") {
		t.Fatalf("nil sender delivery = %+v found=%v err=%v", record, found, err)
	}
	if !strings.Contains(logs.String(), "event delivery attempt failed") {
		t.Fatalf("delivery failure log = %q", logs.String())
	}
	withNilLogger := NewDispatcher(st, c, testConfig(), testRegistry(t, map[string]Sender{}), WithLogger(nil))
	if withNilLogger.logger == nil {
		t.Fatal("WithLogger(nil) cleared logger")
	}
}

func TestRunDispatchesAndStopsOnCancellation(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	c := newTestClock(testInstant)
	event := commitEvent(t, st, transition("run-subject", "application_submitted", "draft", "submitted"))
	delivered := make(chan outbox.Event, 1)
	cfg := testConfig()
	cfg.PollInterval = 5 * time.Millisecond
	dispatcher := NewDispatcher(st, c, cfg, testRegistry(t, map[string]Sender{"local": SenderFunc(
		func(_ context.Context, _ string, ev outbox.Event) error {
			select {
			case delivered <- ev:
			default:
			}
			return nil
		})}))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		dispatcher.Run(ctx)
		close(done)
	}()
	select {
	case got := <-delivered:
		if got.ID != event.ID {
			t.Fatalf("delivered event = %s, want %s", got.ID, event.ID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not dispatch the committed event")
	}
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop after cancellation")
	}
}

func TestDispatchAndLogRecordsPassErrors(t *testing.T) {
	t.Parallel()
	c := newTestClock(testInstant)
	var logs bytes.Buffer
	dispatcher := NewDispatcher(nil, c, testConfig(), testRegistry(t, map[string]Sender{"local": SenderFunc(
		func(context.Context, string, outbox.Event) error { return nil })}),
		WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	dispatcher.dispatchAndLog(t.Context(), nil, func(context.Context) error { return errors.New("failed hook") })
	if !strings.Contains(logs.String(), "post-delivery pass failed") {
		t.Fatalf("missing post-delivery error: %q", logs.String())
	}
	if !strings.Contains(logs.String(), "event delivery pass failed") {
		t.Fatalf("error log = %q", logs.String())
	}
}

func TestRequeueDeadLetterRejectsInconsistentState(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	c := newTestClock(testInstant)
	event := commitEvent(t, st, transition("inconsistent-subject", "application_submitted", "draft", "submitted"))
	cfg := testConfig()
	cfg.MaxAttempts = 1
	dispatcher := NewDispatcher(st, c, cfg, testRegistry(t, map[string]Sender{"local": SenderFunc(
		func(context.Context, string, outbox.Event) error { return errors.New("fail") })}))
	if _, err := dispatcher.DispatchDue(t.Context()); err != nil {
		t.Fatalf("DispatchDue: %v", err)
	}
	if _, err := st.Exec(t.Context(),
		`UPDATE event_delivery SET state = 'pending', next_attempt_at = $2, dead_lettered_at = NULL
		 WHERE destination = 'local' AND event_id = $1`, event.ID, testInstant); err != nil {
		t.Fatalf("force inconsistent delivery state: %v", err)
	}
	if _, err := dispatcher.RequeueDeadLetter(t.Context(), "local", event.ID); err == nil {
		t.Fatal("RequeueDeadLetter on inconsistent state = nil, want error")
	}
}
