package payments

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/payments/payref"
)

const (
	nonTaxOrderTestBody = `{"kind":"non_tax","revenue_code":"fees","payer_text":" Sample payer ","amount":"50.00"}`
	nonTaxPayTestBody   = `{"channel":"bank_transfer","bank_account":"collections","value_date":"2026-12-15"}`
)

func TestPaymentOrderNonTaxCreateAndRead(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	_, pack, c := orderReceiver(t, st)
	handler := NewPaymentOrderHandler(st, pack, c, nil)
	applicant := auth.Principal{ID: paymentOrderTestActor, Roles: []auth.Role{auth.RoleApplicant}}
	order := createNonTaxOrderForTest(t, handler, applicant, "non-tax-create")
	assertNonTaxOrderView(t, order, pack)
	assertStoredNonTaxOrder(t, st, order.Reference)
	assertNonTaxOrderReads(t, handler, order)
	assertNonTaxOrderRefusals(t, handler, st)
	replay := orderPostRequest(t, handler, nonTaxOrderTestBody, applicant, "non-tax-create")
	if replay.Code != http.StatusCreated {
		t.Fatalf("replayed non-tax order = %d %s", replay.Code, replay.Body)
	}
	var replayed PaymentOrder
	if err := json.Unmarshal(replay.Body.Bytes(), &replayed); err != nil ||
		replayed.Reference != order.Reference {
		t.Fatalf("replayed order = %+v, %v", replayed, err)
	}
	assertNonTaxOrderCount(t, st, 1)
}

func createNonTaxOrderForTest(t *testing.T, handler http.Handler, actor auth.Principal,
	key string,
) PaymentOrder {
	t.Helper()
	rec := orderPostRequest(t, handler, nonTaxOrderTestBody, actor, key)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create non-tax order = %d %s", rec.Code, rec.Body)
	}
	var order PaymentOrder
	if err := json.Unmarshal(rec.Body.Bytes(), &order); err != nil {
		t.Fatalf("decode non-tax order %s: %v", rec.Body, err)
	}
	return order
}

func assertNonTaxOrderView(t *testing.T, order PaymentOrder, pack *countrypack.Pack) {
	t.Helper()
	if order.Kind != PaymentOrderKindNonTax || order.State != PaymentOrderStateIssued ||
		order.Amount != nonTaxTestAmount || order.RevenueCode != nonTaxTestCode ||
		order.PayerText != nonTaxTestPayer ||
		order.AccountReference != "" || order.RegistrationReference != "" || order.TaxType != "" ||
		order.LiabilityReference != "" || order.Currency != pack.Currency ||
		order.DueDate != orderTestDay || order.ValidFrom != orderTestDay || order.ValidUntil != "" ||
		order.Revision != 1 || len(order.Lines) != 0 || !payref.Valid(pack.Payments.References.Kind, order.Reference) {
		t.Fatalf("non-tax order = %+v", order)
	}
}

func assertStoredNonTaxOrder(t *testing.T, st *Store, reference string) {
	t.Helper()
	var kind, state, code, payer string
	var amount int64
	var noAccount, noRegistration, noTax, noLiability bool
	err := st.QueryRow(t.Context(), `SELECT kind, state, amount_minor, revenue_code, payer_text,
		liability_reference IS NULL, account_reference IS NULL, registration_reference IS NULL, tax_type IS NULL
		FROM payments.payment_order WHERE reference = $1`, reference).
		Scan(&kind, &state, &amount, &code, &payer, &noLiability, &noAccount, &noRegistration, &noTax)
	if err != nil || kind != PaymentOrderKindNonTax || state != PaymentOrderStateIssued ||
		amount != 5000 || code != nonTaxTestCode || payer != nonTaxTestPayer ||
		!noLiability || !noAccount || !noRegistration || !noTax {
		t.Fatalf("stored non-tax row = %s/%s/%d/%s/%s/%t%t%t%t err=%v",
			kind, state, amount, code, payer, noLiability, noAccount, noRegistration, noTax, err)
	}
	var history int
	if err := st.QueryRow(t.Context(), `SELECT count(*) FROM history_record
		WHERE target_kind = 'payment_order' AND action = 'payment_order_issued'
		AND target = $1 AND changed_fields @> ARRAY['revenue_code','payer_text']`,
		reference).Scan(&history); err != nil || history != 1 {
		t.Fatalf("non-tax history = %d, err = %v", history, err)
	}
}

func assertNonTaxOrderReads(t *testing.T, handler http.Handler, order PaymentOrder) {
	t.Helper()
	applicant := auth.Principal{ID: paymentOrderTestActor, Roles: []auth.Role{auth.RoleApplicant}}
	read := orderGetRequest(t, handler, PaymentOrdersPath+"/"+order.Reference, applicant)
	if read.Code != http.StatusOK {
		t.Fatalf("read non-tax order = %d %s", read.Code, read.Body)
	}
	var got PaymentOrder
	if err := json.Unmarshal(read.Body.Bytes(), &got); err != nil ||
		got.Reference != order.Reference || got.RevenueCode != nonTaxTestCode ||
		got.PayerText != nonTaxTestPayer || got.AccountReference != "" {
		t.Fatalf("read non-tax order = %+v, %v", got, err)
	}
}

func assertNonTaxOrderRefusals(t *testing.T, handler http.Handler, st *Store) {
	t.Helper()
	cases := []struct {
		name    string
		body    string
		pointer string
		reason  string
	}{
		{"unknown code", `{"kind":"non_tax","revenue_code":"missing","payer_text":"Sample payer","amount":"50.00"}`,
			orderRevenueCodePointer, reasonRevenueCodeUnknown},
		{"missing payer", `{"kind":"non_tax","revenue_code":"fees","amount":"50.00"}`,
			orderPayerTextPointer, reasonOrderFieldRequired},
		{"bad amount", `{"kind":"non_tax","revenue_code":"fees","payer_text":"Sample payer","amount":"0.00"}`,
			orderAmountPointer, reasonOrderAmountInvalid},
	}
	for _, tc := range cases {
		rec := orderPostRequest(t, handler, tc.body, staffOrderActor(), "")
		assertOrderProblemIssue(t, rec, http.StatusUnprocessableEntity, tc.pointer, tc.reason)
	}
	assertNonTaxOrderCount(t, st, 1)
}

func assertNonTaxOrderCount(t *testing.T, st *Store, want int) {
	t.Helper()
	var count int
	if err := st.QueryRow(t.Context(), `SELECT count(*) FROM payments.payment_order
		WHERE kind = 'non_tax'`).Scan(&count); err != nil || count != want {
		t.Fatalf("non-tax orders = %d, want %d, err = %v", count, want, err)
	}
}

func payOrderRequest(t *testing.T, handler http.Handler, reference, body string,
	actor auth.Principal, key string,
) *httptest.ResponseRecorder {
	t.Helper()
	path := PaymentOrdersPath + "/" + reference + "/payment"
	req := httptest.NewRequestWithContext(auth.WithPrincipal(t.Context(), actor),
		http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestNonTaxOrderPaymentSendsClearedEvidence(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	_, pack, c := orderReceiver(t, st)
	handler := NewPaymentOrderHandler(st, pack, c, nil)
	order := createNonTaxOrderForTest(t, handler, staffOrderActor(), "non-tax-pay-create")
	rec := payOrderRequest(t, handler, order.Reference, nonTaxPayTestBody, staffOrderActor(), "non-tax-pay")
	if rec.Code != http.StatusOK {
		t.Fatalf("pay non-tax order = %d %s", rec.Code, rec.Body)
	}
	var paid PaymentOrder
	if err := json.Unmarshal(rec.Body.Bytes(), &paid); err != nil ||
		paid.State != PaymentOrderStatePaid || paid.Revision != 2 ||
		paid.Amount != nonTaxTestAmount || paid.RevenueCode != nonTaxTestCode {
		t.Fatalf("paid order = %+v, %v", paid, err)
	}
	assertPaidOrderStored(t, st, order.Reference)
	assertClearedEvidenceOutbox(t, st, order.Reference)
	assertPaidOrderHistory(t, st, order.Reference)
	replay := payOrderRequest(t, handler, order.Reference, nonTaxPayTestBody, staffOrderActor(), "non-tax-pay")
	if replay.Code != http.StatusOK {
		t.Fatalf("replayed payment = %d %s", replay.Code, replay.Body)
	}
	assertClearedEvidenceOutbox(t, st, order.Reference)
}

func assertPaidOrderStored(t *testing.T, st *Store, reference string) {
	t.Helper()
	var state string
	var revision int
	err := st.QueryRow(t.Context(), `SELECT state, revision FROM payments.payment_order
		WHERE reference = $1`, reference).Scan(&state, &revision)
	if err != nil || state != PaymentOrderStatePaid || revision != 2 {
		t.Fatalf("stored paid order = %s rev %d, err = %v", state, revision, err)
	}
}

func assertClearedEvidenceOutbox(t *testing.T, st *Store, reference string) {
	t.Helper()
	var count int
	var eventType, subject, schemaID, purpose, code, payer, amount, channel, bank, valueDate string
	err := st.QueryRow(t.Context(), `SELECT count(*), coalesce(max(event_type), ''),
		coalesce(max(subject), ''), coalesce(max(data->>'schema_id'), ''),
		coalesce(max(data->'target'->>'purpose'), ''), coalesce(max(data->'target'->>'revenue_code'), ''),
		coalesce(max(data->>'payer_text'), ''), coalesce(max(data->>'amount'), ''),
		coalesce(max(data->>'channel'), ''), coalesce(max(data->>'bank_account'), ''),
		coalesce(max(data->>'value_date'), '')
		FROM payments.outbox WHERE event_type = $1 AND subject = $2`,
		PaymentClearedType, reference).
		Scan(&count, &eventType, &subject, &schemaID, &purpose, &code, &payer, &amount,
			&channel, &bank, &valueDate)
	if err != nil || count != 1 || eventType != PaymentClearedType || subject != reference ||
		schemaID != SchemaPaymentCleared || purpose != PaymentOrderKindNonTax || code != nonTaxTestCode ||
		payer != nonTaxTestPayer || amount != nonTaxTestAmount || channel != nonTaxTestChannel ||
		bank != nonTaxTestBankAccount || valueDate != orderTestDay {
		t.Fatalf("cleared outbox = %d %s/%s %s %s/%s %s %s %s/%s/%s err=%v",
			count, eventType, subject, schemaID, purpose, code, payer, amount, channel, bank, valueDate, err)
	}
}

func assertPaidOrderHistory(t *testing.T, st *Store, reference string) {
	t.Helper()
	var rows int
	err := st.QueryRow(t.Context(), `SELECT count(*) FROM history_record
		WHERE target_kind = 'payment_order' AND action = 'payment_order_paid'
		AND target = $1 AND next_state = 'paid'`, reference).Scan(&rows)
	if err != nil || rows != 1 {
		t.Fatalf("paid history rows = %d, err = %v", rows, err)
	}
}

func TestNonTaxOrderPaymentRefusals(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	_, pack, c := orderReceiver(t, st)
	handler := NewPaymentOrderHandler(st, pack, c, nil)
	order := createNonTaxOrderForTest(t, handler, staffOrderActor(), "non-tax-refuse")
	applicant := auth.Principal{ID: paymentOrderTestActor, Roles: []auth.Role{auth.RoleApplicant}}
	rec := payOrderRequest(t, handler, order.Reference, nonTaxPayTestBody, applicant, "")
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), string(domain.ReasonRoleMissing)) {
		t.Fatalf("applicant pay = %d %s", rec.Code, rec.Body)
	}
	assertPayRequestIssues(t, handler, order.Reference)
	if rec := payOrderRequest(t, handler, "RF00UNKNOWN", nonTaxPayTestBody, staffOrderActor(), ""); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown order pay = %d %s", rec.Code, rec.Body)
	}
	assertPaidAndClosedPayment(t, handler, order.Reference)
}

func assertPayRequestIssues(t *testing.T, handler http.Handler, reference string) {
	t.Helper()
	cases := []struct {
		body    string
		pointer string
		reason  string
	}{
		{`{"bank_account":"collections","value_date":"2026-12-15"}`, paymentChannelPointer, reasonOrderFieldRequired},
		{`{"channel":"bank_transfer","value_date":"2026-12-15"}`, paymentBankAccountPointer, reasonOrderFieldRequired},
		{`{"channel":"bank_transfer","bank_account":"collections","value_date":"bad"}`, paymentValueDatePointer, reasonOrderInvalidDate},
	}
	for _, tc := range cases {
		rec := payOrderRequest(t, handler, reference, tc.body, staffOrderActor(), "")
		assertOrderProblemIssue(t, rec, http.StatusUnprocessableEntity, tc.pointer, tc.reason)
	}
}

func assertPaidAndClosedPayment(t *testing.T, handler http.Handler, reference string) {
	t.Helper()
	if rec := payOrderRequest(t, handler, reference, nonTaxPayTestBody, staffOrderActor(), ""); rec.Code != http.StatusOK {
		t.Fatalf("first payment = %d %s", rec.Code, rec.Body)
	}
	closed := payOrderRequest(t, handler, reference, nonTaxPayTestBody, staffOrderActor(), "")
	assertOrderProblemIssue(t, closed, http.StatusConflict, orderStatePointer, string(domain.ReasonOrderClosed))
}

func TestNonTaxOrderPaymentKindAndExpiryRefusals(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	_, pack, c := orderReceiver(t, st)
	handler := NewPaymentOrderHandler(st, pack, c, nil)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	insertOrderRow(t, st, `INSERT INTO payments.payment_order
		(reference, kind, state, account_reference, registration_reference, tax_type,
		 currency, amount_minor, open_by_component, due_date, revision, created_at, updated_at)
		VALUES ('RF61EXV00099', 'composed', 'issued', 'ACC-1', 'REG-1', 'vat',
		 $1, 5000, '{}'::jsonb, '2026-12-15', 1, $2, $2)`, pack.Currency, now)
	taxOrder := payOrderRequest(t, handler, "RF61EXV00099", nonTaxPayTestBody, staffOrderActor(), "")
	assertOrderProblemIssue(t, taxOrder, http.StatusConflict, orderKindPointer, string(domain.ReasonNotAllowed))

	expired := createNonTaxOrderForTest(t, handler, staffOrderActor(), "non-tax-expired")
	insertOrderRow(t, st, `UPDATE payments.payment_order SET valid_until = '2026-12-15'
		WHERE reference = $1`, expired.Reference)
	expiredRec := payOrderRequest(t, handler, expired.Reference, nonTaxPayTestBody, staffOrderActor(), "")
	assertOrderProblemIssue(t, expiredRec, http.StatusConflict,
		orderReferencePointer, string(domain.ReasonPaymentReferenceExpired))

	unknownCode := createNonTaxOrderForTest(t, handler, staffOrderActor(), "non-tax-unknown-code")
	insertOrderRow(t, st, `UPDATE payments.payment_order SET revenue_code = 'missing'
		WHERE reference = $1`, unknownCode.Reference)
	codeRec := payOrderRequest(t, handler, unknownCode.Reference, nonTaxPayTestBody, staffOrderActor(), "")
	assertOrderProblemIssue(t, codeRec, http.StatusUnprocessableEntity,
		orderRevenueCodePointer, reasonRevenueCodeUnknown)
}

func insertOrderRow(t *testing.T, st *Store, query string, args ...any) {
	t.Helper()
	if _, err := st.Exec(t.Context(), query, args...); err != nil {
		t.Fatalf("seed order row: %v", err)
	}
}

func TestNonTaxOrderPaymentHandlerErrors(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	_, pack, c := orderReceiver(t, st)
	handler := NewPaymentOrderHandler(st, pack, c, nil)
	order := createNonTaxOrderForTest(t, handler, staffOrderActor(), "non-tax-errors")
	assertPayDecodeAndUnavailable(t, handler, pack, c, order.Reference)
	assertPayDirectErrors(t, st, pack, c, order.Reference)
	assertPayBadPack(t, st, pack, c, order.Reference)
}

func assertPayDecodeAndUnavailable(t *testing.T, handler http.Handler, pack *countrypack.Pack,
	c clock.Clock, reference string,
) {
	t.Helper()
	rec := payOrderRequest(t, handler, reference, `{`, staffOrderActor(), "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed pay body = %d %s", rec.Code, rec.Body)
	}
	get := orderGetRequest(t, handler, PaymentOrdersPath+"/"+reference+"/payment", staffOrderActor())
	if get.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET pay route = %d %s", get.Code, get.Body)
	}
	unavailable := NewPaymentOrderHandler(nil, pack, c, nil)
	if rec := payOrderRequest(t, unavailable, reference, nonTaxPayTestBody, staffOrderActor(), ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unavailable pay = %d %s", rec.Code, rec.Body)
	}
}

func assertPayDirectErrors(t *testing.T, st *Store, pack *countrypack.Pack, c clock.Clock,
	reference string,
) {
	t.Helper()
	req := PayPaymentOrderRequest{
		Channel: nonTaxTestChannel, BankAccount: nonTaxTestBankAccount, ValueDate: orderTestDay,
	}
	h := paymentOrderHandler{db: st, pack: pack, clock: c, writer: audit.NewWriter(c)}
	if _, err := h.payOrder(t.Context(), staffOrderActor(), "req", " ", req); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("blank reference pay = %v", err)
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := h.payOrder(cancelled, staffOrderActor(), "req", reference, req); err == nil {
		t.Fatal("cancelled transaction paid the order")
	}
	var unavailable paymentOrderHandler
	if _, err := unavailable.payOrder(t.Context(), staffOrderActor(), "req", reference, req); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("unavailable direct pay = %v", err)
	}
}

func TestNonTaxOrderPaymentOutboxCollisionRollsBack(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	_, pack, c := orderReceiver(t, st)
	handler := NewPaymentOrderHandler(st, pack, c, nil)
	order := createNonTaxOrderForTest(t, handler, staffOrderActor(), "non-tax-collision")
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	insertOrderRow(t, st, `INSERT INTO payments.outbox
		(event_id, specversion, event_type, source, subject, revision, sequence, event_time, data, envelope)
		VALUES ($1, '1.0', $2, 'urn:civiclevy:payments', $3, 0,
		 nextval('payments.outbox_sequence_seq'), $4, '{}'::jsonb, '{}'::jsonb)`,
		paymentClearedEventPrefix+order.Reference, PaymentClearedType, order.Reference, now)
	rec := payOrderRequest(t, handler, order.Reference, nonTaxPayTestBody, staffOrderActor(), "")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("colliding evidence pay = %d %s", rec.Code, rec.Body)
	}
	assertOrderState(t, st, order.Reference, PaymentOrderStateIssued)
	var paidHistory int
	err := st.QueryRow(t.Context(), `SELECT count(*) FROM history_record
		WHERE target = $1 AND action = 'payment_order_paid'`, order.Reference).Scan(&paidHistory)
	if err != nil || paidHistory != 0 {
		t.Fatalf("paid history after collision = %d, err = %v", paidHistory, err)
	}
}

func assertPayBadPack(t *testing.T, st *Store, pack *countrypack.Pack, c clock.Clock, reference string) {
	t.Helper()
	badPack := *pack
	badPack.FractionalDigits = -1
	badHandler := NewPaymentOrderHandler(st, &badPack, c, nil)
	rec := payOrderRequest(t, badHandler, reference, nonTaxPayTestBody, staffOrderActor(), "")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("bad pack pay = %d %s", rec.Code, rec.Body)
	}
	assertOrderState(t, st, reference, PaymentOrderStateIssued)
}

func assertOrderState(t *testing.T, st *Store, reference, want string) {
	t.Helper()
	var state string
	if err := st.QueryRow(t.Context(), `SELECT state FROM payments.payment_order
		WHERE reference = $1`, reference).Scan(&state); err != nil || state != want {
		t.Fatalf("order state = %q, want %q, err = %v", state, want, err)
	}
}
