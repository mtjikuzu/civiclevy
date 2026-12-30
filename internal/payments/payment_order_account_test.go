package payments

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const (
	accountOrderRef     = "ACC-1"
	accountOrderOther   = "ACC-2"
	accountOrderThird   = "ACC-3"
	accountOrderMissing = "ACC-MISSING"
)

type fakeOrderAccountFacts struct {
	items map[string]PaymentOrderAccountFact
	err   error
}

func (f fakeOrderAccountFacts) PaymentOrderAccount(ctx context.Context, account string,
) (PaymentOrderAccountFact, error) {
	if err := ctx.Err(); err != nil {
		return PaymentOrderAccountFact{}, err
	}
	if f.err != nil {
		return PaymentOrderAccountFact{}, f.err
	}
	fact, ok := f.items[account]
	if !ok {
		return PaymentOrderAccountFact{}, domain.ErrNotFound
	}
	return fact, nil
}

func TestValidateAccountOrderRequest(t *testing.T) {
	t.Parallel()
	got, issues := validateAccountOrderRequest(CreatePaymentOrderRequest{AccountReference: accountOrderRef})
	if len(issues) != 0 || got.AccountReference != accountOrderRef {
		t.Fatalf("account input = %+v, %+v", got, issues)
	}
	_, issues = validateAccountOrderRequest(CreatePaymentOrderRequest{})
	if len(issues) != 1 || issues[0].Pointer != orderAccountPointer ||
		issues[0].Reason != reasonOrderFieldRequired {
		t.Fatalf("missing account issues = %+v", issues)
	}
}

func accountOrderFacts(pack *countrypack.Pack) fakeOrderAccountFacts {
	return fakeOrderAccountFacts{items: map[string]PaymentOrderAccountFact{
		accountOrderRef: {
			AccountReference: accountOrderRef, RegistrationReference: liabilityTestReg,
			TaxpayerReference: paymentOrderRegistryTP, TaxType: orderTestVAT, Currency: pack.Currency,
		},
		accountOrderOther: {
			AccountReference: accountOrderOther, RegistrationReference: orderTestIncomeReg,
			TaxpayerReference: paymentOrderRegistryTP, TaxType: orderTestIncomeTax, Currency: pack.Currency,
		},
		accountOrderThird: {
			AccountReference: accountOrderThird, RegistrationReference: liabilityTestReg,
			TaxpayerReference: paymentOrderRegistryTP, TaxType: orderTestVAT, Currency: pack.Currency,
		},
	}}
}

func postAccountOrder(t *testing.T, handler http.Handler, account string,
	actor auth.Principal, key string,
) *httptest.ResponseRecorder {
	t.Helper()
	body := `{"kind":"account","account_reference":"` + account + `"}`
	return orderPostRequest(t, handler, body, actor, key)
}

func decodeAccountOrder(t *testing.T, rec *httptest.ResponseRecorder, pack *countrypack.Pack) PaymentOrder {
	t.Helper()
	if rec.Code != http.StatusCreated {
		t.Fatalf("account order = %d %s", rec.Code, rec.Body)
	}
	var order PaymentOrder
	if err := json.Unmarshal(rec.Body.Bytes(), &order); err != nil {
		t.Fatalf("decode account order %s: %v", rec.Body, err)
	}
	if order.Kind != PaymentOrderKindAccount || order.State != PaymentOrderStateIssued ||
		order.Amount != orderZeroAmount || order.Currency != pack.Currency ||
		order.ValidFrom != orderTestDay || order.ValidUntil != "" ||
		order.DueDate != orderTestDay || order.Revision != 1 || len(order.Lines) != 0 ||
		!paymentReferenceValid(pack, order.Reference) {
		t.Fatalf("account order = %+v", order)
	}
	return order
}

func TestAccountOrderReferenceIssuedOncePerAccount(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	facts := accountOrderFacts(pack)
	handler := NewPaymentOrderHandler(st, pack, c, orderTestRegistry(paymentOrderTestActor, nil),
		WithPaymentOrderAccountFacts(facts))
	owner := auth.Principal{ID: paymentOrderTestActor, Roles: []auth.Role{auth.RoleApplicant}}
	first := decodeAccountOrder(t, postAccountOrder(t, handler, accountOrderRef, owner, "order-acct-1"), pack)
	if first.AccountReference != accountOrderRef || first.RegistrationReference != liabilityTestReg ||
		first.TaxType != orderTestVAT {
		t.Fatalf("first account order = %+v", first)
	}
	assertAccountOrderStored(t, st, first, 1)
	replay := decodeAccountOrder(t, postAccountOrder(t, handler, accountOrderRef, owner, ""), pack)
	if replay.Reference != first.Reference {
		t.Fatalf("replayed account order = %s, want %s", replay.Reference, first.Reference)
	}
	assertAccountOrderStored(t, st, first, 1)
	keyed := decodeAccountOrder(t, postAccountOrder(t, handler, accountOrderRef, owner, "order-acct-key"), pack)
	sameKey := decodeAccountOrder(t, postAccountOrder(t, handler, accountOrderRef, owner, "order-acct-key"), pack)
	if keyed.Reference != first.Reference || sameKey.Reference != first.Reference {
		t.Fatalf("keyed account orders = %s / %s", keyed.Reference, sameKey.Reference)
	}
	assertAccountOrderStored(t, st, first, 1)
	second := decodeAccountOrder(t, postAccountOrder(t, handler, accountOrderOther, owner, ""), pack)
	if second.Reference == first.Reference || second.AccountReference != accountOrderOther ||
		second.RegistrationReference != orderTestIncomeReg {
		t.Fatalf("second account order = %+v", second)
	}
	assertAccountOrderStored(t, st, second, 2)
	read := orderGetRequest(t, handler, PaymentOrdersPath+"/"+first.Reference, owner)
	if read.Code != http.StatusOK {
		t.Fatalf("read account order = %d %s", read.Code, read.Body)
	}
	assertAccountOrderHistory(t, st, first.Reference)
}

func assertAccountOrderStored(t *testing.T, st *Store, order PaymentOrder, want int) {
	t.Helper()
	var rows int
	if err := st.QueryRow(t.Context(), `SELECT count(*) FROM payments.payment_order
		WHERE kind = 'account'`).Scan(&rows); err != nil || rows != want {
		t.Fatalf("account orders = %d, want %d, err = %v", rows, want, err)
	}
	var kind, state, registration, taxType string
	var amount int64
	var validUntil string
	if err := st.QueryRow(t.Context(), `SELECT kind, state, registration_reference, tax_type,
		amount_minor, coalesce(valid_until::text, '')
		FROM payments.payment_order WHERE reference = $1`, order.Reference).
		Scan(&kind, &state, &registration, &taxType, &amount, &validUntil); err != nil ||
		kind != PaymentOrderKindAccount || state != PaymentOrderStateIssued ||
		registration != order.RegistrationReference || taxType != order.TaxType ||
		amount != 0 || validUntil != "" {
		t.Fatalf("stored account order = %s/%s/%s/%s/%d/%q err=%v",
			kind, state, registration, taxType, amount, validUntil, err)
	}
}

func assertAccountOrderHistory(t *testing.T, st *Store, reference string) {
	t.Helper()
	var rows int
	if err := st.QueryRow(t.Context(), `SELECT count(*) FROM history_record
		WHERE target_kind = 'payment_order' AND action = 'payment_order_issued'
		AND target = $1`, reference).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("account order history = %d, err = %v", rows, err)
	}
}

func TestAccountOrderReferenceStaysValidAfterAYear(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	facts := accountOrderFacts(pack)
	registry := orderTestRegistry(paymentOrderTestActor, nil)
	handler := NewPaymentOrderHandler(st, pack, c, registry, WithPaymentOrderAccountFacts(facts))
	owner := auth.Principal{ID: paymentOrderTestActor, Roles: []auth.Role{auth.RoleApplicant}}
	order := decodeAccountOrder(t, postAccountOrder(t, handler, accountOrderRef, owner, ""), pack)
	later := clock.NewFixedClock(time.Date(2027, 12, 15, 12, 0, 0, 0, time.UTC))
	job := OrderExpiry{Store: st, Pack: pack, Clock: later}
	if err := job.RunDaily(t.Context(), "account-expiry"); err != nil {
		t.Fatalf("expiry job = %v", err)
	}
	assertAccountOrderStored(t, st, order, 1)
	lookup := NewPaymentReferenceHandler(st, pack, later, registry)
	rec := paymentReferenceRequest(t, lookup, http.MethodGet, paymentReferenceURLPrefix+order.Reference)
	if rec.Code != http.StatusOK {
		t.Fatalf("account reference lookup = %d %s", rec.Code, rec.Body)
	}
	var view PaymentReferenceView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil ||
		view.State != PaymentOrderStateIssued || view.AmountRule != countrypack.AmountRuleOpen ||
		view.ExpectedAmount != orderZeroAmount {
		t.Fatalf("account reference view = %+v, %v; body=%s", view, err, rec.Body)
	}
}

func TestAccountOrderReferenceRefusals(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	facts := accountOrderFacts(pack)
	registry := orderTestRegistry(paymentOrderTestActor, nil)
	handler := NewPaymentOrderHandler(st, pack, c, registry, WithPaymentOrderAccountFacts(facts))
	owner := auth.Principal{ID: paymentOrderTestActor, Roles: []auth.Role{auth.RoleApplicant}}
	assertAccountOrderInputRefusals(t, st, pack, c, facts, handler, owner)
	assertAccountOrderDependencyRefusals(t, st, pack, c, registry, facts, owner)
	staff := postAccountOrder(t, handler, accountOrderThird, staffOrderActor(), "")
	decodeAccountOrder(t, staff, pack)
	var count int
	if err := st.QueryRow(t.Context(), `SELECT count(*) FROM payments.payment_order
		WHERE kind = 'account'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("account orders after refusals = %d, err = %v", count, err)
	}
}

func assertAccountOrderInputRefusals(t *testing.T, st *Store, pack *countrypack.Pack,
	c clock.Clock, facts fakeOrderAccountFacts, handler http.Handler, owner auth.Principal,
) {
	t.Helper()
	missing := orderPostRequest(t, handler, `{"kind":"account"}`, owner, "")
	assertOrderProblemIssue(t, missing, http.StatusUnprocessableEntity,
		orderAccountPointer, reasonOrderFieldRequired)
	unknown := postAccountOrder(t, handler, accountOrderMissing, owner, "")
	if unknown.Code != http.StatusNotFound {
		t.Fatalf("unknown account = %d %s", unknown.Code, unknown.Body)
	}
	otherHandler := NewPaymentOrderHandler(st, pack, c,
		orderTestRegistry(paymentOrderOtherOwner, nil), WithPaymentOrderAccountFacts(facts))
	other := postAccountOrder(t, otherHandler, accountOrderRef, owner, "")
	if other.Code != http.StatusNotFound {
		t.Fatalf("other owner account order = %d %s", other.Code, other.Body)
	}
}

func assertAccountOrderDependencyRefusals(t *testing.T, st *Store, pack *countrypack.Pack,
	c clock.Clock, registry *paymentOrderTestRegistry, facts fakeOrderAccountFacts,
	owner auth.Principal,
) {
	t.Helper()
	noFacts := NewPaymentOrderHandler(st, pack, c, registry)
	unavailable := postAccountOrder(t, noFacts, accountOrderRef, owner, "")
	if unavailable.Code != http.StatusServiceUnavailable {
		t.Fatalf("account order without facts = %d %s", unavailable.Code, unavailable.Body)
	}
	failing := NewPaymentOrderHandler(st, pack, c, registry,
		WithPaymentOrderAccountFacts(fakeOrderAccountFacts{err: errors.New("account facts failed")}))
	failed := postAccountOrder(t, failing, accountOrderRef, owner, "")
	if failed.Code != http.StatusInternalServerError {
		t.Fatalf("failing account facts = %d %s", failed.Code, failed.Body)
	}
	noRegistry := NewPaymentOrderHandler(st, pack, c, nil, WithPaymentOrderAccountFacts(facts))
	unowned := postAccountOrder(t, noRegistry, accountOrderRef, owner, "")
	if unowned.Code != http.StatusServiceUnavailable {
		t.Fatalf("account order without registry = %d %s", unowned.Code, unowned.Body)
	}
	scopeBoom := orderTestRegistry(paymentOrderTestActor, nil)
	scopeBoom.scopeErr = errors.New("account scope failed")
	scopeFail := NewPaymentOrderHandler(st, pack, c, scopeBoom, WithPaymentOrderAccountFacts(facts))
	scopeRec := postAccountOrder(t, scopeFail, accountOrderRef, owner, "")
	if scopeRec.Code != http.StatusInternalServerError {
		t.Fatalf("account order scope failure = %d %s", scopeRec.Code, scopeRec.Body)
	}
}

func TestAccountOrderReferenceBadPackAndLoader(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	facts := accountOrderFacts(pack)
	registry := orderTestRegistry(paymentOrderTestActor, nil)
	handler := NewPaymentOrderHandler(st, pack, c, registry, WithPaymentOrderAccountFacts(facts))
	owner := auth.Principal{ID: paymentOrderTestActor, Roles: []auth.Role{auth.RoleApplicant}}
	order := decodeAccountOrder(t, postAccountOrder(t, handler, accountOrderRef, owner, ""), pack)
	badPack := *pack
	badPack.FractionalDigits = -1
	bad := NewPaymentOrderHandler(st, &badPack, c, registry, WithPaymentOrderAccountFacts(facts))
	rec := postAccountOrder(t, bad, accountOrderRef, owner, "")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("account order bad pack = %d %s", rec.Code, rec.Body)
	}
	assertAccountOrderStored(t, st, order, 1)
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := loadAccountPaymentOrder(cancelled, st, order.AccountReference); err == nil {
		t.Fatal("cancelled account loader succeeded")
	}
}
