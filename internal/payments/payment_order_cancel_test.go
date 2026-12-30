package payments

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	cancelReasonValue     = "No longer needed"
	cancelReasonBody      = `{"reason":" No longer needed "}`
	cancelEmptyReasonBody = `{"reason":"   "}`
	cancelOtherOwner      = "other-owner"
)

func cancelOrderRequest(t *testing.T, handler http.Handler, reference, body string,
	actor auth.Principal, key string,
) *httptest.ResponseRecorder {
	t.Helper()
	path := PaymentOrdersPath + "/" + reference + "/cancellation"
	ctx := api.WithRequestID(t.Context(), "payment-order-cancel-test")
	if actor.ID != "" {
		ctx = auth.WithPrincipal(ctx, actor)
	}
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func ownerApplicant() auth.Principal {
	return auth.Principal{ID: paymentOrderTestActor, Roles: []auth.Role{auth.RoleApplicant}}
}

func cancelFixture(t *testing.T) (*Store, *countrypack.Pack, clock.Clock) {
	t.Helper()
	st := openHistoryStore(t)
	receiver, pack, c := orderReceiver(t, st)
	orderSeedFact(t, receiver, orderSeedFactInput{
		Ref: liabilityTestRef, Account: liabilityTestAccount, Registration: liabilityTestReg,
		TaxType: orderTestVAT, Due: "2026-04-24", Settlement: "open", Amount: "700.00",
	})
	return st, pack, c
}

func createComposedOrderForCancel(t *testing.T, handler http.Handler, pack *countrypack.Pack) PaymentOrder {
	t.Helper()
	rec := orderPostRequest(t, handler,
		`{"kind":"composed","lines":[{"liability_reference":"LIAB-1","amount":"100.00"}]}`,
		ownerApplicant(), "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("create composed order = %d %s", rec.Code, rec.Body)
	}
	var order PaymentOrder
	if err := json.Unmarshal(rec.Body.Bytes(), &order); err != nil ||
		order.Kind != PaymentOrderKindComposed || order.State != PaymentOrderStateIssued ||
		order.Revision != 1 || order.Currency != pack.Currency {
		t.Fatalf("created composed order = %+v, %v", order, err)
	}
	return order
}

func cancellationHandler(st *Store, pack *countrypack.Pack, c clock.Clock,
	registry *paymentOrderTestRegistry,
) http.Handler {
	return NewPaymentOrderHandler(st, pack, c, registry)
}

func TestOwnerCancelsIssuedOrder(t *testing.T) {
	t.Parallel()
	st, pack, c := cancelFixture(t)
	handler := cancellationHandler(st, pack, c, orderTestRegistry(paymentOrderTestActor, nil))
	order := createComposedOrderForCancel(t, handler, pack)
	rec := cancelOrderRequest(t, handler, order.Reference, cancelReasonBody, ownerApplicant(), "cancel-key")
	if rec.Code != http.StatusOK {
		t.Fatalf("cancel order = %d %s", rec.Code, rec.Body)
	}
	var cancelled PaymentOrder
	if err := json.Unmarshal(rec.Body.Bytes(), &cancelled); err != nil ||
		cancelled.Reference != order.Reference || cancelled.State != PaymentOrderStateCancelled ||
		cancelled.Revision != 2 || len(cancelled.Lines) != 1 ||
		!cancelled.UpdatedAt.Equal(c.Now().UTC()) {
		t.Fatalf("cancelled order = %+v, %v", cancelled, err)
	}
	assertOrderStateAndRevision(t, st, order.Reference, PaymentOrderStateCancelled, 2)
	assertCancelledHistory(t, st, order.Reference)
	replay := cancelOrderRequest(t, handler, order.Reference, cancelReasonBody, ownerApplicant(), "cancel-key")
	if replay.Code != http.StatusOK {
		t.Fatalf("replayed cancel = %d %s", replay.Code, replay.Body)
	}
	var replayed PaymentOrder
	if err := json.Unmarshal(replay.Body.Bytes(), &replayed); err != nil ||
		replayed.State != PaymentOrderStateCancelled || replayed.Revision != 2 {
		t.Fatalf("replayed cancelled order = %+v, %v", replayed, err)
	}
	assertOrderStateAndRevision(t, st, order.Reference, PaymentOrderStateCancelled, 2)
	if rows := cancelledHistoryCount(t, st, order.Reference); rows != 1 {
		t.Fatalf("cancelled history after replay = %d", rows)
	}
	closed := cancelOrderRequest(t, handler, order.Reference, cancelReasonBody, ownerApplicant(), "")
	assertOrderProblemIssue(t, closed, http.StatusConflict, orderStatePointer, string(domain.ReasonOrderClosed))
}

func assertOrderStateAndRevision(t *testing.T, st *Store, reference, state string, revision int) {
	t.Helper()
	var gotState string
	var gotRevision int
	if err := st.QueryRow(t.Context(), `SELECT state, revision FROM payments.payment_order
		WHERE reference = $1`, reference).Scan(&gotState, &gotRevision); err != nil ||
		gotState != state || gotRevision != revision {
		t.Fatalf("order %s = %s rev %d, want %s rev %d, err = %v",
			reference, gotState, gotRevision, state, revision, err)
	}
}

func cancelledHistoryCount(t *testing.T, st *Store, reference string) int {
	t.Helper()
	var rows int
	if err := st.QueryRow(t.Context(), `SELECT count(*) FROM history_record
		WHERE target_kind = 'payment_order' AND action = $1 AND target = $2`,
		PaymentOrderCancelledAction, reference).Scan(&rows); err != nil {
		t.Fatalf("cancelled history count = %v", err)
	}
	return rows
}

func assertCancelledHistory(t *testing.T, st *Store, reference string) {
	t.Helper()
	var rows int
	var previous, next, reason string
	var targetRevision int
	err := st.QueryRow(t.Context(), `SELECT count(*), coalesce(max(previous_state), ''),
		coalesce(max(next_state), ''), coalesce(max(reason), ''), coalesce(max(target_revision), 0)
		FROM history_record WHERE target_kind = 'payment_order' AND action = $1 AND target = $2`,
		PaymentOrderCancelledAction, reference).
		Scan(&rows, &previous, &next, &reason, &targetRevision)
	if err != nil || rows != 1 || previous != PaymentOrderStateIssued ||
		next != PaymentOrderStateCancelled || reason != cancelReasonValue || targetRevision != 2 {
		t.Fatalf("cancelled history = %d/%s/%s/%q/%d, err = %v",
			rows, previous, next, reason, targetRevision, err)
	}
}

func TestOwnerCancellationRefusals(t *testing.T) {
	t.Parallel()
	st, pack, c := cancelFixture(t)
	handler := cancellationHandler(st, pack, c, orderTestRegistry(paymentOrderTestActor, nil))
	order := createComposedOrderForCancel(t, handler, pack)
	assertCancelBadReasons(t, handler, order.Reference)
	assertCancelRoleRefusals(t, handler, order.Reference)
	assertCancelOwnerRefusals(t, st, pack, c, handler, order.Reference)
	assertCancelUnknownAndNonTax(t, handler)
	assertOrderStateAndRevision(t, st, order.Reference, PaymentOrderStateIssued, 1)
	if rows := cancelledHistoryCount(t, st, order.Reference); rows != 0 {
		t.Fatalf("cancelled history after refusals = %d", rows)
	}
	closedCancellation := cancelOrderRequest(t, handler, order.Reference, cancelReasonBody,
		ownerApplicant(), "")
	if closedCancellation.Code != http.StatusOK {
		t.Fatalf("later owner cancel = %d %s", closedCancellation.Code, closedCancellation.Body)
	}
}

func assertCancelBadReasons(t *testing.T, handler http.Handler, reference string) {
	t.Helper()
	for _, body := range []string{`{}`, cancelEmptyReasonBody} {
		rec := cancelOrderRequest(t, handler, reference, body, ownerApplicant(), "")
		assertOrderProblemIssue(t, rec, http.StatusUnprocessableEntity,
			orderReasonPointer, reasonOrderReasonRequired)
	}
	malformed := cancelOrderRequest(t, handler, reference, `{`, ownerApplicant(), "")
	if malformed.Code != http.StatusBadRequest {
		t.Fatalf("malformed cancel = %d %s", malformed.Code, malformed.Body)
	}
}

func assertCancelRoleRefusals(t *testing.T, handler http.Handler, reference string) {
	t.Helper()
	for _, actor := range []auth.Principal{
		staffOrderActor(),
		{ID: "cancel-maker", Roles: []auth.Role{auth.RoleMaker}},
	} {
		rec := cancelOrderRequest(t, handler, reference, cancelReasonBody, actor, "")
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), string(domain.ReasonRoleMissing)) {
			t.Fatalf("roleless cancel = %d %s", rec.Code, rec.Body)
		}
	}
}

func assertCancelOwnerRefusals(t *testing.T, st *Store, pack *countrypack.Pack, c clock.Clock,
	handler http.Handler, reference string,
) {
	t.Helper()
	otherHandler := cancellationHandler(st, pack, c, orderTestRegistry(cancelOtherOwner, nil))
	rec := cancelOrderRequest(t, otherHandler, reference, cancelReasonBody, ownerApplicant(), "")
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), string(domain.ReasonOwnerOnly)) {
		t.Fatalf("other owner cancel = %d %s", rec.Code, rec.Body)
	}
	intruder := auth.Principal{ID: "intruder", Roles: []auth.Role{auth.RoleApplicant}}
	rec = cancelOrderRequest(t, handler, reference, cancelReasonBody, intruder, "")
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), string(domain.ReasonOwnerOnly)) {
		t.Fatalf("intruder cancel = %d %s", rec.Code, rec.Body)
	}
}

func assertCancelUnknownAndNonTax(t *testing.T, handler http.Handler) {
	t.Helper()
	unknown := cancelOrderRequest(t, handler, "RF00UNKNOWN", cancelReasonBody, ownerApplicant(), "")
	if unknown.Code != http.StatusNotFound {
		t.Fatalf("unknown order cancel = %d %s", unknown.Code, unknown.Body)
	}
	nonTax := createNonTaxOrderForTest(t, handler, staffOrderActor(), "cancel-non-tax")
	nonTaxCancel := cancelOrderRequest(t, handler, nonTax.Reference, cancelReasonBody, ownerApplicant(), "")
	if nonTaxCancel.Code != http.StatusNotFound {
		t.Fatalf("non-tax cancel = %d %s", nonTaxCancel.Code, nonTaxCancel.Body)
	}
}

func TestOwnerCancellationClosedStates(t *testing.T) {
	t.Parallel()
	st, pack, c := cancelFixture(t)
	handler := cancellationHandler(st, pack, c, orderTestRegistry(paymentOrderTestActor, nil))
	for _, state := range []string{
		PaymentOrderStatePartPaid, PaymentOrderStatePaid,
		PaymentOrderStateExpired, PaymentOrderStateCancelled,
	} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			order := createComposedOrderForCancel(t, handler, pack)
			if _, err := st.Exec(t.Context(), `UPDATE payments.payment_order SET state = $2
				WHERE reference = $1`, order.Reference, state); err != nil {
				t.Fatal(err)
			}
			rec := cancelOrderRequest(t, handler, order.Reference, cancelReasonBody, ownerApplicant(), "")
			assertOrderProblemIssue(t, rec, http.StatusConflict, orderStatePointer, string(domain.ReasonOrderClosed))
			if rows := cancelledHistoryCount(t, st, order.Reference); rows != 0 {
				t.Fatalf("closed state %s recorded history %d", state, rows)
			}
		})
	}
}

func TestOwnerCancellationServiceErrors(t *testing.T) {
	t.Parallel()
	st, pack, c := cancelFixture(t)
	handler := cancellationHandler(st, pack, c, orderTestRegistry(paymentOrderTestActor, nil))
	order := createComposedOrderForCancel(t, handler, pack)
	assertCancellationRegistryFailures(t, st, pack, c, order.Reference)
	unavailable := NewPaymentOrderHandler(nil, pack, c, orderTestRegistry(paymentOrderTestActor, nil))
	if rec := cancelOrderRequest(t, unavailable, order.Reference, cancelReasonBody,
		ownerApplicant(), ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unavailable cancel = %d %s", rec.Code, rec.Body)
	}
	noRegistry := NewPaymentOrderHandler(st, pack, c, nil)
	if rec := cancelOrderRequest(t, noRegistry, order.Reference, cancelReasonBody,
		ownerApplicant(), ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("registryless cancel = %d %s", rec.Code, rec.Body)
	}
	badPack := *pack
	badPack.FractionalDigits = -1
	bad := NewPaymentOrderHandler(st, &badPack, c, orderTestRegistry(paymentOrderTestActor, nil))
	if rec := cancelOrderRequest(t, bad, order.Reference, cancelReasonBody,
		ownerApplicant(), ""); rec.Code != http.StatusInternalServerError {
		t.Fatalf("bad pack cancel = %d %s", rec.Code, rec.Body)
	}
	assertOrderStateAndRevision(t, st, order.Reference, PaymentOrderStateIssued, 1)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet,
		PaymentOrdersPath+"/"+order.Reference+"/cancellation", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET cancellation = %d %s", rec.Code, rec.Body)
	}
	assertCancelDirectErrors(t, st, pack, c, order.Reference)
}

func assertCancellationRegistryFailures(t *testing.T, st *Store, pack *countrypack.Pack,
	c clock.Clock, reference string,
) {
	t.Helper()
	boom := errors.New("registry failed")
	cases := []struct {
		name      string
		configure func(*paymentOrderTestRegistry)
		status    int
	}{
		{"registration failure", func(r *paymentOrderTestRegistry) { r.registrationErr = boom },
			http.StatusInternalServerError},
		{"missing registration", func(r *paymentOrderTestRegistry) { r.registrationErr = domain.ErrNotFound },
			http.StatusNotFound},
		{"scope failure", func(r *paymentOrderTestRegistry) { r.scopeErr = boom },
			http.StatusInternalServerError},
		{"blank taxpayer", func(r *paymentOrderTestRegistry) { r.registration.TaxpayerReference = "" },
			http.StatusNotFound},
		{"empty owner", func(r *paymentOrderTestRegistry) { r.owner = "" },
			http.StatusNotFound},
	}
	for _, tc := range cases {
		registry := orderTestRegistry(paymentOrderTestActor, nil)
		tc.configure(registry)
		rec := cancelOrderRequest(t, orderTestHandler(t, st, pack, c, registry), reference,
			cancelReasonBody, ownerApplicant(), "")
		if rec.Code != tc.status {
			t.Fatalf("%s cancel = %d %s", tc.name, rec.Code, rec.Body)
		}
	}
}

func assertCancelDirectErrors(t *testing.T, st *Store, pack *countrypack.Pack, c clock.Clock,
	reference string,
) {
	t.Helper()
	h := paymentOrderHandler{db: st, pack: pack, clock: c,
		registry: orderTestRegistry(paymentOrderTestActor, nil), writer: audit.NewWriter(c)}
	if _, err := h.cancelOrder(t.Context(), ownerApplicant(), "req", " ", CancelPaymentOrderRequest{
		Reason: cancelReasonValue,
	}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("blank reference cancel = %v", err)
	}
	if _, err := h.cancelOrder(t.Context(), staffOrderActor(), "req", reference, CancelPaymentOrderRequest{
		Reason: cancelReasonValue,
	}); err == nil {
		t.Fatal("staff direct cancel accepted")
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := h.cancelOrder(cancelled, ownerApplicant(), "req", reference, CancelPaymentOrderRequest{
		Reason: cancelReasonValue,
	}); err == nil {
		t.Fatal("cancelled transaction cancelled the order")
	}
	var noWriter paymentOrderHandler
	noWriter.db, noWriter.pack, noWriter.clock, noWriter.registry = st, pack, c,
		orderTestRegistry(paymentOrderTestActor, nil)
	if _, err := noWriter.cancelOrder(t.Context(), ownerApplicant(), "req", reference,
		CancelPaymentOrderRequest{Reason: cancelReasonValue}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("writerless cancel = %v", err)
	}
	var unavailable paymentOrderHandler
	if _, err := unavailable.cancelOrder(t.Context(), ownerApplicant(), "req", reference,
		CancelPaymentOrderRequest{Reason: cancelReasonValue}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("unavailable cancel = %v", err)
	}
}

func TestCancelOrderRoleAndRequest(t *testing.T) {
	t.Parallel()
	if err := cancelOrderRole(ownerApplicant()); err != nil {
		t.Fatalf("owner role = %v", err)
	}
	for _, actor := range []auth.Principal{
		{},
		staffOrderActor(),
		{ID: "maker", Roles: []auth.Role{auth.RoleMaker}},
	} {
		if err := cancelOrderRole(actor); err == nil {
			t.Fatalf("role %+v accepted", actor)
		}
	}
	if issues := validateCancelPaymentOrderRequest(CancelPaymentOrderRequest{
		Reason: cancelReasonValue,
	}); len(issues) != 0 {
		t.Fatalf("valid cancellation issues = %+v", issues)
	}
	issues := validateCancelPaymentOrderRequest(CancelPaymentOrderRequest{})
	if len(issues) != 1 || issues[0].Pointer != orderReasonPointer ||
		issues[0].Reason != reasonOrderReasonRequired {
		t.Fatalf("missing reason issues = %+v", issues)
	}
	row := storedPaymentOrder{
		Kind: PaymentOrderKindNonTax, AccountReference: liabilityTestAccount,
	}
	if refs := orderOwnerRegistrations(row); len(refs) != 0 {
		t.Fatalf("non-tax owner registrations = %v", refs)
	}
	row = storedPaymentOrder{Kind: PaymentOrderKindLiability, RegistrationReference: liabilityTestReg}
	if refs := orderOwnerRegistrations(row); len(refs) != 1 || refs[0] != liabilityTestReg {
		t.Fatalf("liability owner registrations = %v", refs)
	}
	row = storedPaymentOrder{Kind: PaymentOrderKindComposed, Lines: []storedPaymentOrderLine{
		{RegistrationReference: liabilityTestReg},
		{RegistrationReference: liabilityTestReg},
		{RegistrationReference: orderTestIncomeReg},
		{RegistrationReference: ""},
	}}
	refs := orderOwnerRegistrations(row)
	if len(refs) != 2 || refs[0] != liabilityTestReg || refs[1] != orderTestIncomeReg {
		t.Fatalf("composed owner registrations = %v", refs)
	}
	row = storedPaymentOrder{Kind: PaymentOrderKindComposed, RegistrationReference: liabilityTestReg}
	if refs := orderOwnerRegistrations(row); len(refs) != 1 || refs[0] != liabilityTestReg {
		t.Fatalf("composed fallback registrations = %v", refs)
	}
}

func TestOrderExpiryTransitions(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		from, to string
		want     bool
	}{
		{"issued to paid", PaymentOrderStateIssued, PaymentOrderStatePaid, true},
		{"issued to cancelled", PaymentOrderStateIssued, PaymentOrderStateCancelled, true},
		{"issued to expired", PaymentOrderStateIssued, PaymentOrderStateExpired, true},
		{"part paid to paid", PaymentOrderStatePartPaid, PaymentOrderStatePaid, true},
		{"part paid to expired", PaymentOrderStatePartPaid, PaymentOrderStateExpired, true},
		{"part paid to cancelled", PaymentOrderStatePartPaid, PaymentOrderStateCancelled, false},
		{"paid to expired", PaymentOrderStatePaid, PaymentOrderStateExpired, false},
		{"cancelled to expired", PaymentOrderStateCancelled, PaymentOrderStateExpired, false},
		{"expired to issued", PaymentOrderStateExpired, PaymentOrderStateIssued, false},
		{"issued to issued", PaymentOrderStateIssued, PaymentOrderStateIssued, false},
		{"unknown to expired", "unknown", PaymentOrderStateExpired, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := paymentOrderCanMove(tc.from, tc.to); got != tc.want {
				t.Fatalf("move %s -> %s = %t, want %t", tc.from, tc.to, got, tc.want)
			}
		})
	}
}
