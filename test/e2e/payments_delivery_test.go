package e2e

import (
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/simulated/payments"
	"github.com/mtjikuzu/civiclevy/internal/wiring"
)

func startPaymentsApp(t *testing.T, label string, adjust func(*countrypack.Pack)) *app {
	t.Helper()
	environment := map[string]string{
		payments.ModeEnv:           payments.ModeSimulated,
		wiring.PayoutChannelDirEnv: t.TempDir(),
	}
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
