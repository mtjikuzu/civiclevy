package e2e

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/simulated/payments"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/wiring"
)

// Start before registration so even the first liability is routed to Payments.
func startRealPayments(t *testing.T, label string, adjust func(*countrypack.Pack), env map[string]string) *app {
	t.Helper()
	a := startPaymentsAppWithEnv(t, label, adjust, env)
	if a.environment[payments.ModeEnv] == payments.ModeSimulated || a.environment[accountingFixtureDir] != "" {
		t.Fatal("money journey requires Payments and Accounting with simulated intake disabled")
	}
	paymentFamilyBackfill(t, a)
	for _, family := range paymentcontract.SenderFamilies() {
		touristCutoverTakeover(t, a, family)
	}
	return a
}

func startPaymentsApp(t *testing.T, label string, adjust func(*countrypack.Pack)) *app {
	t.Helper()
	return startPaymentsAppWithEnv(t, label, adjust, nil)
}

// Only tests that send simulated instructions opt in to the additional route.
func startSimulatedPayments(t *testing.T, label string, adjust func(*countrypack.Pack)) *app {
	t.Helper()
	return startSimulatedPaymentsWithEnv(t, label, adjust, nil)
}

func startSimulatedPaymentsWithEnv(t *testing.T, label string, adjust func(*countrypack.Pack), extra map[string]string) *app {
	t.Helper()
	env := map[string]string{payments.ModeEnv: payments.ModeSimulated}
	maps.Copy(env, extra)
	return startPaymentsAppWithEnv(t, label, adjust, env)
}

func startPaymentsAppWithEnv(t *testing.T, label string, adjust func(*countrypack.Pack),
	extra map[string]string,
) *app {
	t.Helper()
	environment := map[string]string{
		wiring.PayoutChannelDirEnv: t.TempDir(),
	}
	maps.Copy(environment, extra)
	return startAppWithClock(t, newTestDatabase(t, label).url, adjust, deliveryStepped,
		environment, newMutableClock(testInstant))
}

func paymentMessage(action string, fields map[string]any) map[string]any {
	fields["message"] = action
	return fields
}

func sendPaymentsMessage(t *testing.T, a *app, key string, message map[string]any) {
	t.Helper()
	step := "payments " + key
	raw := journeyBody(t, step, message)
	resp, err := a.do(t.Context(), http.MethodPost, payments.Path, testTokenService, raw, key)
	if err != nil {
		t.Fatalf("%s: %v", step, err)
	}
	journeyStatus(t, step, resp, http.StatusCreated)
}

func stepPaymentsDelivery(t *testing.T, a *app) {
	t.Helper()
	a.dispatchPass(t)
}

func drainPaymentsDelivery(t *testing.T, a *app) {
	t.Helper()
	a.drainDelivery(t, 20)
}

// redeliverOutboxEvent marks one acknowledged delivery pending again so the
// production dispatcher delivers the same stored event a second time.
func redeliverOutboxEvent(t *testing.T, a *app, st *store.Store, deliveries, eventID string) {
	t.Helper()
	redeliverOutboxEventTo(t, a, st, deliveries, "", eventID)
}

// redeliverOutboxEventTo is redeliverOutboxEvent for one destination, for an
// event that has been delivered to several.
func redeliverOutboxEventTo(t *testing.T, a *app, st *store.Store, deliveries, destination, eventID string) {
	t.Helper()
	now := a.clock.Now().UTC()
	tag, err := st.Exec(t.Context(), `UPDATE `+deliveries+`
		SET state='pending', next_attempt_at=$3, acknowledged_at=NULL,
		    dead_lettered_at=NULL, lease_owner='', lease_token='',
		    lease_expires_at=NULL, last_error='', updated_at=$3
		WHERE event_id=$1 AND ($2 = '' OR destination=$2) AND state='acknowledged'`, eventID, destination, now)
	if err != nil {
		t.Fatalf("reset delivery for %s: %v", eventID, err)
	}
	if tag.RowsAffected() != 1 {
		t.Fatalf("reset delivery for %s affected %d rows, want 1", eventID, tag.RowsAffected())
	}
}

// providerCallback is one signed provider callback ready to send. A journey
// sets Secret to sign with another key and SignedAt to sign at another instant.
type providerCallback struct {
	Provider string
	Body     map[string]any
	SignedAt time.Time
	Secret   string
}

// postProviderCallback signs the callback the way a provider does and posts it
// to the provider callback route without a principal.
func postProviderCallback(t *testing.T, a *app, cb providerCallback) httpResult {
	t.Helper()
	raw := journeyBody(t, "provider callback", cb.Body)
	timestamp := strconv.FormatInt(cb.SignedAt.Unix(), 10)
	mac := hmac.New(sha256.New, []byte(cb.Secret))
	mac.Write([]byte(timestamp + "." + raw))
	path := strings.Replace(paymentsmodule.ProviderCallbacksPath, "{provider}", cb.Provider, 1)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, a.baseURL+path,
		strings.NewReader(raw))
	if err != nil {
		t.Fatalf("build provider callback: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(paymentsmodule.CallbackTimestampHeader, timestamp)
	req.Header.Set(paymentsmodule.CallbackSignatureHeader, hex.EncodeToString(mac.Sum(nil)))
	resp, err := a.client.Do(req)
	if err != nil {
		t.Fatalf("post provider callback: %v", err)
	}
	data, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if readErr != nil || closeErr != nil {
		t.Fatalf("read provider callback answer: %v / %v", readErr, closeErr)
	}
	return httpResult{Status: resp.StatusCode, Header: resp.Header.Clone(), Body: data}
}
