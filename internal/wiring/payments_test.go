package wiring

import (
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/server"
	"github.com/mtjikuzu/civiclevy/internal/simulated/payments"
)

const paymentBody = `{"message":"payment_cleared","payment_reference":"PAY-12","amount":"125.25","currency":"example","value_date":"2026-12-12","channel":"bank_transfer","bank_account":"BANK-1","target":{"registration_reference":"CLREG-0000000000000001","tax_type":"vat"}}`

func TestPaymentsIntakeAndAccountingDelivery(t *testing.T) {
	t.Parallel()
	base, registry, filing, accounting := openAccountingModuleStores(t)
	st, err := payments.OpenStore(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	stores := &Stores{Registry: registry, Filing: filing, Accounting: accounting, Payments: st}
	t.Cleanup(st.Close)
	if err := stores.Ready(t.Context()); err != nil {
		t.Fatal(err)
	}
	c, pack := wiringPack(t)
	start := func(mode string) (*Services, http.Handler) {
		t.Helper()
		env := map[string]string{"CIVICLEVY_PAYMENTS_MODE": mode}
		svc, err := Build(registry, pack, c, func(key string) string { return env[key] }, slog.New(slog.DiscardHandler),
			WithFilingStore(filing), WithAccountingStore(accounting), WithPaymentsStore(st))
		if err != nil {
			t.Fatal(err)
		}
		return svc, server.New(c, registry, nil, auth.NewSyntheticResolver(DemoPrincipals()), Routes(pack, svc)...)
	}
	_, disabled := start("real")
	rec := postPayment(t, disabled)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "simulated_sender_disabled") {
		t.Fatalf("disabled intake = %d %s", rec.Code, rec.Body)
	}
	svc, enabled := start("simulated")
	first := postPayment(t, enabled)
	if first.Code != http.StatusCreated {
		t.Fatalf("intake = %d %s", first.Code, first.Body)
	}
	replay := postPayment(t, enabled)
	if replay.Code != first.Code || replay.Body.String() != first.Body.String() {
		t.Fatalf("replay = %d %s", replay.Code, replay.Body)
	}
	var id, source, subject string
	if err := st.QueryRow(t.Context(), `SELECT event_id,envelope->>'source',subject FROM payments.outbox`).Scan(&id, &source, &subject); err != nil {
		t.Fatal(err)
	}
	if source != "urn:civiclevy:payments" || subject != wiringRegistration || !strings.Contains(first.Body.String(), id) {
		t.Fatalf("event %q from %q for %q", id, source, subject)
	}
	assertAccountingDispatch(t, svc.Dispatcher, 1, 0)
	assertAccountingDispatch(t, svc.Dispatcher, 0, 0)
	assertAccountingDelivery(t, svc.Dispatcher, id, delivery.StateAcknowledged, 1, "")
	assertAccountingJournalRows(t, accounting, 0)
	if rec := postPayment(t, disabled); rec.Code != http.StatusForbidden {
		t.Fatalf("replay after disabling sender = %d", rec.Code)
	}
}

func TestPaymentsDeliveryRejectsMalformedEvidence(t *testing.T) {
	t.Parallel()
	if _, err := decodePaymentEnvelope([]byte("{")); err == nil {
		t.Error("invalid envelope decoded")
	}
	event, err := decodePaymentEnvelope([]byte("{}"))
	if err != nil || !errors.Is(event.PayloadError, domain.ErrMalformedPayload) {
		t.Fatalf("invalid envelope: %v, %v", event.PayloadError, err)
	}
	future := delivery.Event{Source: payments.Source, Type: payments.PaymentClearedType, Data: []byte(`{"schema_id":"PaymentCleared","schema_version":2}`)}
	if err := accountingMessages(nil).SendEvent(t.Context(), "accounting", future); !errors.Is(err, domain.ErrUnknownVersion) {
		t.Fatalf("unsupported evidence version = %v", err)
	}
}

func postPayment(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/simulated-payments/messages", strings.NewReader(paymentBody))
	req.Header.Set("X-Synthetic-Principal", "service")
	req.Header.Set("Idempotency-Key", "test-cleared")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}
