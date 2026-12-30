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

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/payments/payref"
)

type fakeOrderPlanFacts struct {
	items map[string][]PlanInstalmentFact
	err   error
}

func (f fakeOrderPlanFacts) PlanInstalments(ctx context.Context,
	planReference string,
) ([]PlanInstalmentFact, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if f.err != nil {
		return nil, f.err
	}
	return f.items[planReference], nil
}

type orderSeedFactInput struct {
	Ref, Account, Registration, TaxType, Due, Settlement, Amount string
}

func orderSeedFact(t *testing.T, receiver *LiabilityFactReceiver, input orderSeedFactInput) {
	t.Helper()
	payload := liabilityTestJSON(t, func(m map[string]any) {
		m["liability_reference"] = input.Ref
		m["account_reference"] = input.Account
		m["registration_reference"] = input.Registration
		m["tax_type"] = input.TaxType
		m["due_date"] = input.Due
		m[liabilityTestSettlementField] = input.Settlement
		m[liabilityTestOpenField] = map[string]any{liabilityTestComponent: input.Amount}
	})
	receiveOrderFact(t, receiver, payload)
}

func orderPostRequest(t *testing.T, handler http.Handler, body string,
	actor auth.Principal, key string,
) *httptest.ResponseRecorder {
	t.Helper()
	ctx := api.WithRequestID(t.Context(), "payment-order-test")
	if actor.ID != "" {
		ctx = auth.WithPrincipal(ctx, actor)
	}
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, PaymentOrdersPath, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func orderGetRequest(t *testing.T, handler http.Handler, path string,
	actor auth.Principal,
) *httptest.ResponseRecorder {
	t.Helper()
	ctx := auth.WithPrincipal(t.Context(), actor)
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func staffOrderActor() auth.Principal {
	return auth.Principal{ID: "order-officer", Roles: []auth.Role{RolePaymentsOfficer}, Office: "A"}
}

func decodeOrderProblem(t *testing.T, rec *httptest.ResponseRecorder) api.Problem {
	t.Helper()
	var problem api.Problem
	if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil {
		t.Fatalf("decode problem %s: %v", rec.Body, err)
	}
	return problem
}

func assertOrderProblemIssue(t *testing.T, rec *httptest.ResponseRecorder, status int,
	pointer, reason string,
) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status = %d body=%s, want %d", rec.Code, rec.Body, status)
	}
	problem := decodeOrderProblem(t, rec)
	if len(problem.Errors) != 1 || problem.Errors[0].Pointer != pointer ||
		problem.Errors[0].Reason != reason {
		t.Fatalf("problem errors = %+v, want %s %s (body=%s)",
			problem.Errors, pointer, reason, rec.Body)
	}
}

func TestPaymentOrderCreate(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	receiver, pack, c := orderReceiver(t, st)
	orderSeedFact(t, receiver, orderSeedFactInput{
		Ref: liabilityTestRef, Account: liabilityTestAccount, Registration: liabilityTestReg,
		TaxType: "vat", Due: "2026-04-24", Settlement: "open", Amount: "700.00",
	})
	orderSeedFact(t, receiver, orderSeedFactInput{
		Ref: orderTestIncomeRef, Account: "ACC-2", Registration: orderTestIncomeReg,
		TaxType: orderTestIncomeTax, Due: "2026-05-01", Settlement: "open", Amount: "300.00",
	})
	orderSeedFact(t, receiver, orderSeedFactInput{
		Ref: "LIAB-CLOSED", Account: liabilityTestAccount, Registration: liabilityTestReg,
		TaxType: "vat", Due: "2026-04-24", Settlement: "settled", Amount: "0.00",
	})
	orderSeedFact(t, receiver, orderSeedFactInput{
		Ref: "PLAN-LIAB", Account: "ACC-PLAN", Registration: "REG-PLAN",
		TaxType: "vat", Due: "2026-04-01", Settlement: "open", Amount: "500.00",
	})
	orderSeedFact(t, receiver, orderSeedFactInput{
		Ref: "ADV-LIAB", Account: "ACC-ADV", Registration: "REG-ADV",
		TaxType: "vat", Due: "2026-04-24", Settlement: "open", Amount: "100.00",
	})
	handler := NewPaymentOrderHandler(st, pack, c, orderTestRegistry(paymentOrderTestActor, nil))
	order := createComposedHappyOrder(t, handler, pack)
	assertComposedOrderStored(t, st, order.Reference)
	assertComposedOrderHistory(t, st, order.Reference)
	assertComposedOrderReads(t, handler, order)
	assertComposedOrderRejects(t, handler, st)
	assertComposedOrderIdempotency(t, handler, st)
	assertPlanOrderScenarios(t, st, pack, c)
	assertAdvanceOrderScenarios(t, st, pack, c)
	assertPaymentOrderCreateGuards(t, st, pack, c, handler)
}

func createComposedHappyOrder(t *testing.T, handler http.Handler,
	pack *countrypack.Pack,
) PaymentOrder {
	t.Helper()
	rec := orderPostRequest(t, handler,
		`{"kind":"composed","lines":[{"liability_reference":"LIAB-1","amount":"700.00"},`+
			`{"liability_reference":"LIAB-INCOME","amount":"300.00"}]}`,
		staffOrderActor(), "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("compose = %d %s", rec.Code, rec.Body)
	}
	var order PaymentOrder
	if err := json.Unmarshal(rec.Body.Bytes(), &order); err != nil {
		t.Fatal(err)
	}
	if order.Kind != PaymentOrderKindComposed || order.State != PaymentOrderStateIssued ||
		order.Amount != "1000.00" || len(order.Lines) != 2 ||
		order.Lines[0].LiabilityReference != liabilityTestRef ||
		order.Lines[0].Amount != "700.00" || order.Lines[1].TaxType != orderTestIncomeTax ||
		order.Lines[1].Amount != "300.00" || order.DueDate != "2026-04-24" ||
		order.ValidFrom != orderTestDay || order.ValidUntil != "2026-12-29" ||
		rec.Header().Get("Location") != PaymentOrdersPath+"/"+order.Reference {
		t.Fatalf("composed order = %+v location=%q", order, rec.Header().Get("Location"))
	}
	if !payref.Valid(pack.Payments.References.Kind, order.Reference) {
		t.Fatalf("reference %q does not verify", order.Reference)
	}
	return order
}

func assertComposedOrderStored(t *testing.T, st *Store, reference string) {
	t.Helper()
	var lines int
	var amount int64
	err := st.QueryRow(t.Context(), `SELECT count(*), coalesce(sum(amount_minor), 0)
		FROM payments.payment_order_line WHERE order_reference = $1`, reference).Scan(&lines, &amount)
	if err != nil || lines != 2 || amount != 100000 {
		t.Fatalf("stored lines=%d amount=%d err=%v", lines, amount, err)
	}
}

func assertComposedOrderHistory(t *testing.T, st *Store, reference string) {
	t.Helper()
	var historyRows int
	err := st.QueryRow(t.Context(), `SELECT count(*) FROM history_record
		WHERE target_kind = 'payment_order' AND action = 'payment_order_issued' AND target = $1`,
		reference).Scan(&historyRows)
	if err != nil || historyRows != 1 {
		t.Fatalf("history rows = %d, err=%v", historyRows, err)
	}
}

func assertComposedOrderReads(t *testing.T, handler http.Handler, order PaymentOrder) {
	t.Helper()
	owner := auth.Principal{ID: paymentOrderTestActor, Roles: []auth.Role{auth.RoleApplicant}}
	readBack := orderGetRequest(t, handler, PaymentOrdersPath+"/"+order.Reference, owner)
	if readBack.Code != http.StatusOK {
		t.Fatalf("read composed = %d %s", readBack.Code, readBack.Body)
	}
	var readOrder PaymentOrder
	if err := json.Unmarshal(readBack.Body.Bytes(), &readOrder); err != nil ||
		len(readOrder.Lines) != 2 || readOrder.Amount != "1000.00" {
		t.Fatalf("read composed order = %s, %v", readBack.Body, err)
	}
	list := orderGetRequest(t, handler,
		"/api/v1/taxpayer-accounts/"+liabilityTestAccount+"/payment-orders", staffOrderActor())
	if list.Code != http.StatusOK {
		t.Fatalf("list composed = %d %s", list.Code, list.Body)
	}
	var listed []PaymentOrder
	if err := json.Unmarshal(list.Body.Bytes(), &listed); err != nil {
		t.Fatalf("decode listed orders %s: %v", list.Body, err)
	}
	foundListed := false
	for _, item := range listed {
		if item.Reference == order.Reference && len(item.Lines) == 2 {
			foundListed = true
		}
	}
	if !foundListed {
		t.Fatalf("listed account orders = %s", list.Body)
	}
}

func assertComposedOrderRejects(t *testing.T, handler http.Handler, st *Store) {
	t.Helper()
	tooLarge := orderPostRequest(t, handler,
		`{"kind":"composed","lines":[{"liability_reference":"LIAB-1","amount":"800.00"}]}`,
		staffOrderActor(), "")
	assertOrderProblemIssue(t, tooLarge, http.StatusUnprocessableEntity,
		"/lines/0/amount", reasonLineAmountInvalid)
	unknown := orderPostRequest(t, handler,
		`{"kind":"composed","lines":[{"liability_reference":"LIAB-MISSING","amount":"1.00"}]}`,
		staffOrderActor(), "")
	assertOrderProblemIssue(t, unknown, http.StatusUnprocessableEntity,
		"/lines/0/liability_reference", reasonLiabilityUnknown)
	closed := orderPostRequest(t, handler,
		`{"kind":"composed","lines":[{"liability_reference":"LIAB-CLOSED","amount":"1.00"}]}`,
		staffOrderActor(), "")
	assertOrderProblemIssue(t, closed, http.StatusConflict,
		"/lines/0/liability_reference", string(domain.ReasonLiabilityNotOpen))
	var count int
	if err := st.QueryRow(t.Context(), `SELECT count(*) FROM payments.payment_order
		WHERE kind = 'composed'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("composed orders after refusals = %d, err=%v", count, err)
	}
}

func assertComposedOrderIdempotency(t *testing.T, handler http.Handler, st *Store) {
	t.Helper()
	body := `{"kind":"composed","lines":[{"liability_reference":"LIAB-1","amount":"700.00"}]}`
	first := orderPostRequest(t, handler, body, staffOrderActor(), "order-key-1")
	second := orderPostRequest(t, handler, body, staffOrderActor(), "order-key-1")
	if first.Code != http.StatusCreated || second.Code != http.StatusCreated {
		t.Fatalf("replayed statuses = %d/%d", first.Code, second.Code)
	}
	var a, b PaymentOrder
	if err := json.Unmarshal(first.Body.Bytes(), &a); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(second.Body.Bytes(), &b); err != nil || a.Reference != b.Reference {
		t.Fatalf("replayed orders = %+v / %+v, %v", a, b, err)
	}
	var orders, lines int
	err := st.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM payments.payment_order WHERE kind = 'composed'),
		(SELECT count(*) FROM payments.payment_order_line WHERE order_reference = $1)`,
		a.Reference).Scan(&orders, &lines)
	if err != nil || orders != 2 || lines != 1 {
		t.Fatalf("idempotent rows = %d/%d err=%v", orders, lines, err)
	}
}

func assertPlanOrderScenarios(t *testing.T, st *Store, pack *countrypack.Pack, c clock.Clock) {
	t.Helper()
	facts := fakeOrderPlanFacts{items: map[string][]PlanInstalmentFact{
		"PLAN-1": {
			{LiabilityReference: "PLAN-LIAB", DueDate: "2026-04-01", Amount: "500.00", State: "open"},
			{LiabilityReference: "PLAN-OLD", DueDate: "2026-03-01", Amount: "100.00", State: "settled"},
		},
	}}
	handler := NewPaymentOrderHandler(st, pack, c, orderTestRegistry(paymentOrderTestActor, nil),
		WithPaymentOrderPlanFacts(facts))
	rec := orderPostRequest(t, handler,
		`{"kind":"plan","plan_reference":"PLAN-1","amount":"125.50"}`, staffOrderActor(), "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("plan order = %d %s", rec.Code, rec.Body)
	}
	var order PaymentOrder
	if err := json.Unmarshal(rec.Body.Bytes(), &order); err != nil ||
		order.Kind != PaymentOrderKindPlan || order.PlanReference != "PLAN-1" ||
		order.Amount != "125.50" || order.DueDate != "2026-04-01" ||
		order.ValidFrom != orderTestDay || order.ValidUntil != "" ||
		order.AccountReference != "ACC-PLAN" || len(order.Lines) != 0 {
		t.Fatalf("plan order = %+v, %v", order, err)
	}
	missing := orderPostRequest(t, handler,
		`{"kind":"plan","plan_reference":"PLAN-UNKNOWN","amount":"10.00"}`, staffOrderActor(), "")
	assertOrderProblemIssue(t, missing, http.StatusConflict,
		orderPlanPointer, string(domain.ReasonPlanNotPayable))
	applicant := auth.Principal{ID: paymentOrderTestActor, Roles: []auth.Role{auth.RoleApplicant}}
	ownerHandler := NewPaymentOrderHandler(st, pack, c, orderTestRegistry(paymentOrderTestActor, nil),
		WithPaymentOrderPlanFacts(facts))
	if rec := orderPostRequest(t, ownerHandler,
		`{"kind":"plan","plan_reference":"PLAN-1","amount":"10.00"}`, applicant, ""); rec.Code != http.StatusCreated {
		t.Fatalf("owner plan order = %d %s", rec.Code, rec.Body)
	}
	noFact := fakeOrderPlanFacts{items: map[string][]PlanInstalmentFact{
		"PLAN-NOFACT": {{LiabilityReference: "MISSING", DueDate: "2026-04-01", State: "open"}},
	}}
	noFactHandler := NewPaymentOrderHandler(st, pack, c, orderTestRegistry(paymentOrderTestActor, nil),
		WithPaymentOrderPlanFacts(noFact))
	if rec := orderPostRequest(t, noFactHandler,
		`{"kind":"plan","plan_reference":"PLAN-NOFACT","amount":"10.00"}`, applicant, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("owner plan order without fact = %d %s", rec.Code, rec.Body)
	}
	boom := errors.New("plan facts failed")
	failing := NewPaymentOrderHandler(st, pack, c, orderTestRegistry(paymentOrderTestActor, nil),
		WithPaymentOrderPlanFacts(fakeOrderPlanFacts{err: boom}))
	failed := orderPostRequest(t, failing,
		`{"kind":"plan","plan_reference":"PLAN-1","amount":"10.00"}`, staffOrderActor(), "")
	if failed.Code != http.StatusInternalServerError {
		t.Fatalf("failing plan facts = %d %s", failed.Code, failed.Body)
	}
}

func assertAdvanceOrderScenarios(t *testing.T, st *Store, pack *countrypack.Pack, c clock.Clock) {
	t.Helper()
	handler := NewPaymentOrderHandler(st, pack, c, orderTestRegistry(paymentOrderTestActor, nil))
	rec := orderPostRequest(t, handler,
		`{"kind":"advance","account_reference":"ACC-ADV","period_start":"2026-01-01","period_end":"2026-03-31"}`,
		staffOrderActor(), "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("advance order = %d %s", rec.Code, rec.Body)
	}
	var order PaymentOrder
	if err := json.Unmarshal(rec.Body.Bytes(), &order); err != nil ||
		order.Kind != PaymentOrderKindAdvance || order.AccountReference != "ACC-ADV" ||
		order.PeriodStart != "2026-01-01" || order.PeriodEnd != "2026-03-31" ||
		order.Amount != "0.00" || order.DueDate != "2026-03-31" ||
		order.ValidFrom != orderTestDay || order.ValidUntil != "" {
		t.Fatalf("advance order = %+v, %v", order, err)
	}
	invalid := orderPostRequest(t, handler,
		`{"kind":"advance","period_start":"2026-01-01","period_end":"2026-03-31"}`,
		staffOrderActor(), "")
	assertOrderProblemIssue(t, invalid, http.StatusUnprocessableEntity,
		orderAccountPointer, reasonOrderFieldRequired)
	applicant := auth.Principal{ID: paymentOrderTestActor, Roles: []auth.Role{auth.RoleApplicant}}
	ownerHandler := NewPaymentOrderHandler(st, pack, c, orderTestRegistry(paymentOrderTestActor, nil))
	if rec := orderPostRequest(t, ownerHandler,
		`{"kind":"advance","account_reference":"ACC-ADV","period_start":"2026-01-01","period_end":"2026-03-31"}`,
		applicant, ""); rec.Code != http.StatusCreated {
		t.Fatalf("owner advance order = %d %s", rec.Code, rec.Body)
	}
	if rec := orderPostRequest(t, ownerHandler,
		`{"kind":"advance","account_reference":"ACC-MISSING","period_start":"2026-01-01","period_end":"2026-03-31"}`,
		applicant, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("owner advance order without fact = %d %s", rec.Code, rec.Body)
	}
}

func assertPaymentOrderCreateGuards(t *testing.T, st *Store, pack *countrypack.Pack,
	c clock.Clock, handler http.Handler,
) {
	t.Helper()
	body := `{"kind":"composed","lines":[{"liability_reference":"LIAB-1","amount":"100.00"}]}`
	if rec := orderPostRequest(t, handler, body, auth.Principal{}, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous compose = %d %s", rec.Code, rec.Body)
	}
	maker := auth.Principal{ID: "maker", Roles: []auth.Role{auth.RoleMaker}}
	if rec := orderPostRequest(t, handler, body, maker, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("maker compose = %d %s", rec.Code, rec.Body)
	}
	if rec := orderPostRequest(t, handler, `{"kind":"unknown"}`, staffOrderActor(), ""); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("unknown kind = %d %s", rec.Code, rec.Body)
	}
	if rec := orderPostRequest(t, handler, `{`, staffOrderActor(), ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad json = %d %s", rec.Code, rec.Body)
	}
	ownerHandler := NewPaymentOrderHandler(st, pack, c, orderTestRegistry("other-owner", nil))
	applicant := auth.Principal{ID: paymentOrderTestActor, Roles: []auth.Role{auth.RoleApplicant}}
	if rec := orderPostRequest(t, ownerHandler, body, applicant, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("other owner compose = %d %s", rec.Code, rec.Body)
	}
	ownHandler := NewPaymentOrderHandler(st, pack, c, orderTestRegistry(paymentOrderTestActor, nil))
	if rec := orderPostRequest(t, ownHandler, body, applicant, ""); rec.Code != http.StatusCreated {
		t.Fatalf("own compose = %d %s", rec.Code, rec.Body)
	}
	unavailable := NewPaymentOrderHandler(nil, pack, c, orderTestRegistry(paymentOrderTestActor, nil))
	if rec := orderPostRequest(t, unavailable, body, staffOrderActor(), ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unavailable compose = %d %s", rec.Code, rec.Body)
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, PaymentOrdersPath, nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET collection = %d %s", rec.Code, rec.Body)
	}
	planUnavailable := NewPaymentOrderHandler(st, pack, c, orderTestRegistry(paymentOrderTestActor, nil))
	planRec := orderPostRequest(t, planUnavailable,
		`{"kind":"plan","plan_reference":"PLAN-1","amount":"10.00"}`, staffOrderActor(), "")
	if planRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("plan without facts = %d %s", planRec.Code, planRec.Body)
	}
	if _, found, err := loadOrderLiabilityFact(t.Context(), st, ""); err != nil || found {
		t.Fatalf("blank liability fact = found %t, err %v", found, err)
	}
	if _, _, err := orderValidity(pack, "missing", time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)); err == nil {
		t.Fatal("missing policy validity accepted")
	}
}
