package wiring

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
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
	assertInstructionDelivery(t, enabled, svc.Dispatcher)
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
	return postPaymentsMessage(t, h, paymentBody, "test-cleared")
}

func postPaymentsMessage(t *testing.T, h http.Handler, body, key string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, payments.Path, strings.NewReader(body))
	req.Header.Set("X-Synthetic-Principal", "service")
	req.Header.Set("Idempotency-Key", key)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func assertInstructionDelivery(t *testing.T, h http.Handler, dispatcher *delivery.Dispatcher) {
	t.Helper()
	for _, body := range []string{
		`{"message":"refund_reservation_requested","refund_reference":"REF-1","account_reference":"ACC-1","amount":"50"}`,
		`{"message":"refund_cancelled","refund_reference":"REF-1"}`,
		`{"message":"refund_approved","refund_reference":"REF-2","amount":"25.5"}`,
		`{"message":"refund_disbursed","refund_reference":"REF-2","amount":"25.50","bank_account":"BANK-2"}`,
		`{"message":"refund_failed","refund_reference":"REF-3"}`,
		`{"message":"refund_recalled","refund_reference":"REF-2"}`,
		`{"message":"refund_interest_due","refund_reference":"REF-4","days_of_delay":30}`,
		`{"message":"tourist_refund_paid","claim_reference":"CLM-1","amount":"24","bank_account":"BANK-2"}`,
		`{"message":"plan_activated","plan_reference":"PLAN-1","account_reference":"ACC-1","covered_liabilities":[{"liability_reference":"LIA-1","amount":"10"}],"instalments":[{"number":1,"due_date":"2027-01-01","capital":"10","interest":"0"}]}`,
		`{"message":"plan_terminated","plan_reference":"PLAN-1"}`,
	} {
		rec := postPaymentsMessage(t, h, body, "")
		var response struct {
			ID string `json:"event_id"`
		}
		if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &response) != nil {
			t.Fatalf("intake of %s = %d %s", body, rec.Code, rec.Body)
		}
		assertAccountingDispatch(t, dispatcher, 1, 0)
		assertAccountingDelivery(t, dispatcher, response.ID, delivery.StateAcknowledged, 1, "")
	}
}

func TestAccountingRejectsRefundApprovedFromAnotherSource(t *testing.T) {
	t.Parallel()
	event := delivery.Event{
		Source: "urn:civiclevy:filing", Type: "io.civiclevy.payments.refund_approved", Action: "refund_approved",
		Data: []byte(`{"schema_id":"RefundApproved","schema_version":1,"refund_reference":"REF-2","amount":"25.50"}`),
	}
	handoffs := delivery.EventSenderFunc(func(context.Context, string, delivery.Event) error {
		t.Fatal("refund routed to Filing handoffs")
		return nil
	})
	if err := accountingMessages(handoffs).SendEvent(t.Context(), "accounting", event); !errors.Is(err, accounting.ErrSourceNotAuthorised) {
		t.Fatalf("wrong source = %v, want source_not_authorised", err)
	}
}

func TestPaymentsEnvelopeRejectsWrongSourceBeforeDelivery(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"specversion":"1.0","id":"evt-1","source":"urn:civiclevy:filing",
		"type":"io.civiclevy.payments.refund_approved","subject":"REF-2","sequence":1,"time":"2027-02-01T00:00:00Z"}`)
	got, err := decodePaymentEnvelope(raw)
	if err != nil || !errors.Is(got.PayloadError, accounting.ErrSourceNotAuthorised) {
		t.Fatalf("decode = %+v, err=%v", got, err)
	}
}
