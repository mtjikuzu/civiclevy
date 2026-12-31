package e2e

import (
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/payments/payref"
)

const (
	jp01Label             = "jp01orderreference"
	jp01FiledDay          = "2027-01-05"
	jp01FiledTime         = "09:00:00"
	jp01Amount1200        = "1200.00"
	jp01Amount900         = "900.00"
	jp01ZeroAmount        = "0.00"
	jp01MaskedPayer       = "Example H. L."
	jp01OriginalKey       = "jp01-vat-original"
	jp01AmendKey          = "jp01-vat-amendment"
	jp01ComposedKey       = "jp01-composed-order"
	jp01ExpiryRequest     = "jp01-order-expiry"
	jp01StepAmend         = "T1 starts amendment"
	jp01StepSaveDraft     = "T1 saves return draft"
	jp01StepAccountOrder  = "T1 opens account order"
	jp01StepCompose       = "T1 composes order"
	jp01StepLookup        = "anonymous reference lookup"
	jp01ReturnReason      = "T1 corrects the assessed amount"
	jp01ReferencePointer  = "/reference"
	jp01SettlementOpen    = "open"
	jp01ReferencePath     = "/api/v1/payment-references/"
	jp01OrdersPath        = "/api/v1/payment-orders"
	jp01OrderItemPath     = "/api/v1/payment-orders/"
	jp01AccountPath       = "/api/v1/taxpayer-accounts/"
	jp01OrdersSuffix      = "/payment-orders"
	jp01LiabilitiesPath   = "/liabilities"
	jp01ExpiredHistorySQL = `SELECT count(*) FROM history_record
		WHERE target_kind = 'payment_order' AND action = $1 AND target = $2`
)

type jp01StoredEvent struct {
	revision int
	data     []byte
}

type jp01LiabilitySummary struct {
	Reference  string `json:"liability_reference"`
	Settlement string `json:"settlement"`
	Open       string `json:"open"`
}

// TestJP01IssueOrderForAssessedLiabilityAndLookItsReferenceUp proves that an
// assessed liability gets one standing order whose reference follows amendments,
// that the public lookup exposes only what a bank needs, and that dated orders
// expire while account references do not.
func TestJP01IssueOrderForAssessedLiabilityAndLookItsReferenceUp(t *testing.T) {
	t.Parallel()
	a := startPaymentsApp(t, jp01Label, nil)
	owner := cast.Taxpayer.Token
	vatAccount, returnRef := jp01SetupTaxpayerAndReturn(t, a, owner)
	order := jp01FirstIssuedOrder(t, a, owner, vatAccount)
	jp01AssertLookup(t, a, order.Reference, paymentsmodule.PaymentOrderStateIssued,
		countrypack.AmountRulePartialAllowed, jp01Amount1200)
	jp01AssertInvalidReferenceRefused(t, a, order.Reference)
	jp01AssertAgentReadRefused(t, a, order.Reference)
	order = jp01AmendAndAssertOrder(t, a, owner, vatAccount, returnRef, order)
	jp01ReplaySettlementEvents(t, a, order.LiabilityReference)
	jp01AssertReplayLeftOneOrder(t, a, owner, vatAccount, order)
	jp01AssertComposedOrderExpiry(t, a, owner, order)
	accountReference := jp01CreateAccountOrder(t, a, owner, vatAccount)
	jp01AssertAccountOrderValidAfterAYear(t, a, accountReference)
	jp01AssertLookupRateLimit(t, a, accountReference)
}

func jp01SetupTaxpayerAndReturn(t *testing.T, a *app, owner string) (string, string) {
	t.Helper()
	fx := registerTaxpayerWithVAT(t, a, registrationSetup{Kind: "organisation", Applicant: owner})
	party := a1sNewParty(t, a, fx, owner)
	income := a1sActivateType(party, a1sIncomeTax, "income_annual")
	jp01Drain(t, a)
	vatAccount := party.vat.accountRef()
	incomeAccount := income.accountRef()
	if vatAccount == "" || incomeAccount == "" || vatAccount == incomeAccount {
		t.Fatalf("T1 accounts = vat %q income %q, want two accounts", vatAccount, incomeAccount)
	}
	clk := newFilingClock(t, a)
	clk.atLocal(jp01FiledDay, jp01FiledTime)
	clk.runDailyWork()
	return vatAccount, jp01FileReturn(t, a, owner, party.vat.reference)
}

func jp01FileReturn(t *testing.T, a *app, token, registration string) string {
	t.Helper()
	obligation := filingOpenObligation(t, a, token, registration)
	opened := filingOpenReturn(t, a, token, obligation.Reference)
	jp01SaveDraft(t, a, token, opened.Reference, 1, jp01VATFields(jp01Amount1200))
	submitted := a.filingSubmitCall(t, "T1 files VAT return", http.MethodPost,
		jp01ReturnPath(opened.Reference)+"/submission", token, `{"acknowledged_warnings":[]}`, jp01OriginalKey)
	version := journeyDecodeResponse[filing.ReturnVersionView](t, "T1 files VAT return",
		submitted, http.StatusCreated)
	if version.Return != opened.Reference || version.Version != 1 {
		t.Fatalf("filed VAT version = %+v, want version 1 of %s", version, opened.Reference)
	}
	jp01Drain(t, a)
	return opened.Reference
}

func jp01VATFields(netTax string) map[string]any {
	inputVAT := "800.00"
	if netTax == jp01Amount900 {
		inputVAT = "1100.00"
	}
	return map[string]any{
		"box_01_std_sales":   "20000.00",
		"box_02_output_vat":  "2000.00",
		"box_03_input_vat":   inputVAT,
		"box_04_import_vat":  jp01ZeroAmount,
		"box_05_net_tax_due": netTax,
	}
}

func jp01SaveDraft(t *testing.T, a *app, token, returnRef string, revision int,
	fields map[string]any,
) {
	t.Helper()
	body := journeyBody(t, jp01StepSaveDraft, map[string]any{
		"revision": revision, "fields": fields,
	})
	resp := journeyCall(t, a, jp01StepSaveDraft, http.MethodPut,
		jp01ReturnPath(returnRef)+"/draft", token, body)
	journeyStatus(t, jp01StepSaveDraft, resp, http.StatusOK)
}

func jp01ReturnPath(returnRef string) string {
	return "/api/v1/returns/" + returnRef
}

func jp01FirstIssuedOrder(t *testing.T, a *app, token, account string) paymentsmodule.PaymentOrder {
	t.Helper()
	order := jp01OnlyOrder(t, a, token, account)
	if order.Kind != paymentsmodule.PaymentOrderKindLiability ||
		order.State != paymentsmodule.PaymentOrderStateIssued ||
		order.Amount != jp01Amount1200 || order.AccountReference != account ||
		!strings.HasPrefix(order.Reference, "RF") ||
		!payref.Valid(a.pack.Payments.References.Kind, order.Reference) ||
		order.LiabilityReference == "" {
		t.Fatalf("first liability order = %+v, want one issued 1200.00 order with a verifiable RF reference", order)
	}
	jp01AssertLedgerOpen(t, a, token, account, order.LiabilityReference, jp01Amount1200)
	return order
}

func jp01OnlyOrder(t *testing.T, a *app, token, account string) paymentsmodule.PaymentOrder {
	t.Helper()
	orders := jp01AccountOrders(t, a, token, account)
	if len(orders) != 1 {
		t.Fatalf("account orders = %+v, want one order", orders)
	}
	return orders[0]
}

func jp01AccountOrders(t *testing.T, a *app, token, account string) []paymentsmodule.PaymentOrder {
	t.Helper()
	resp := journeyCall(t, a, "read account payment orders", http.MethodGet,
		jp01AccountPath+account+jp01OrdersSuffix, token, "")
	return journeyDecodeResponse[[]paymentsmodule.PaymentOrder](t,
		"read account payment orders", resp, http.StatusOK)
}

func jp01ReadOrder(t *testing.T, a *app, token, reference string) paymentsmodule.PaymentOrder {
	t.Helper()
	resp := journeyCall(t, a, "read payment order", http.MethodGet, jp01OrderItemPath+reference, token, "")
	return journeyDecodeResponse[paymentsmodule.PaymentOrder](t,
		"read payment order", resp, http.StatusOK)
}

func jp01AssertLedgerOpen(t *testing.T, a *app, token, account, liability, want string) {
	t.Helper()
	resp := journeyCall(t, a, "read account liabilities", http.MethodGet,
		jp01AccountPath+account+jp01LiabilitiesPath, token, "")
	liabilities := journeyDecodeResponse[[]jp01LiabilitySummary](t,
		"read account liabilities", resp, http.StatusOK)
	for _, item := range liabilities {
		if item.Reference != liability {
			continue
		}
		if item.Open != want || item.Settlement != jp01SettlementOpen {
			t.Fatalf("ledger liability %s = open %s settlement %s, want open %s settlement open",
				liability, item.Open, item.Settlement, want)
		}
		return
	}
	t.Fatalf("ledger liabilities = %+v, want %s", liabilities, liability)
}

func jp01AssertLookup(t *testing.T, a *app, reference, state, rule, amount string) {
	t.Helper()
	resp := jp01LookupCall(t, a, reference)
	journeyStatus(t, jp01StepLookup, resp, http.StatusOK)
	var body map[string]any
	journeyDecode(t, jp01StepLookup, resp, &body)
	want := map[string]any{
		"state": state, "amount_rule": rule, "expected_amount": amount,
		"payer_name": jp01MaskedPayer,
	}
	if !reflect.DeepEqual(body, want) {
		t.Fatalf("anonymous lookup = %+v, want %+v", body, want)
	}
}

func jp01LookupCall(t *testing.T, a *app, reference string) httpResult {
	t.Helper()
	return journeyCall(t, a, jp01StepLookup, http.MethodGet,
		jp01ReferencePath+reference, "", "")
}

func jp01AssertLookupProblem(t *testing.T, a *app, reference string, status int,
	pointer, reason string,
) {
	t.Helper()
	resp := jp01LookupCall(t, a, reference)
	problem := journeyProblemResponse(t, "refused reference lookup", resp, status)
	jp01AssertProblemIssue(t, "refused reference lookup", problem, pointer, reason)
}

func jp01AssertProblemIssue(t *testing.T, step string, problem api.Problem, pointer, reason string) {
	t.Helper()
	for _, issue := range problem.Errors {
		if issue.Pointer == pointer && issue.Reason == reason && issue.Detail != "" {
			return
		}
	}
	t.Fatalf("%s: errors = %+v, want %s %s", step, problem.Errors, pointer, reason)
}

func jp01AssertInvalidReferenceRefused(t *testing.T, a *app, reference string) {
	t.Helper()
	changed := jp01ChangeOneCharacter(reference)
	resp := jp01LookupCall(t, a, changed)
	problem := journeyProblemResponse(t, "invalid reference lookup", resp, http.StatusUnprocessableEntity)
	jp01AssertProblemIssue(t, "invalid reference lookup", problem,
		jp01ReferencePointer, "payment_reference_invalid")
}

func jp01ChangeOneCharacter(reference string) string {
	replacement := byte('1')
	if reference[len(reference)-1] == replacement {
		replacement = '2'
	}
	return reference[:len(reference)-1] + string(replacement)
}

func jp01AssertAgentReadRefused(t *testing.T, a *app, reference string) {
	t.Helper()
	resp := journeyCall(t, a, "agent without mandate reads order", http.MethodGet,
		jp01OrderItemPath+reference, cast.Representative.Token, "")
	journeyProblem(t, "agent without mandate reads order", resp, http.StatusNotFound)
}

func jp01AmendAndAssertOrder(t *testing.T, a *app, token, account, returnRef string,
	before paymentsmodule.PaymentOrder,
) paymentsmodule.PaymentOrder {
	t.Helper()
	started := journeyCall(t, a, jp01StepAmend, http.MethodPost,
		jp01ReturnPath(returnRef)+"/amendments", token,
		journeyBody(t, jp01StepAmend, map[string]any{"reason": jp01ReturnReason}))
	journeyStatus(t, jp01StepAmend, started, http.StatusCreated)
	jp01SaveDraft(t, a, token, returnRef, 1, jp01VATFields(jp01Amount900))
	submitted := a.filingSubmitCall(t, "T1 submits amended return", http.MethodPost,
		jp01ReturnPath(returnRef)+"/submission", token,
		`{"acknowledged_warnings":[],"confirm_supersede":true}`, jp01AmendKey)
	version := journeyDecodeResponse[filing.ReturnVersionView](t,
		"T1 submits amended return", submitted, http.StatusCreated)
	if version.Version != 2 {
		t.Fatalf("amended VAT version = %+v, want version 2", version)
	}
	jp01Drain(t, a)
	after := jp01OnlyOrder(t, a, token, account)
	if after.Reference != before.Reference || after.Amount != jp01Amount900 ||
		after.State != paymentsmodule.PaymentOrderStateIssued || after.Revision <= before.Revision {
		t.Fatalf("amended liability order = %+v, want %s at 900.00 with a higher revision",
			after, before.Reference)
	}
	jp01AssertLedgerOpen(t, a, token, account, after.LiabilityReference, jp01Amount900)
	return after
}

func jp01LoadSettlementEvents(t *testing.T, a *app, liability string) []jp01StoredEvent {
	t.Helper()
	rows, err := a.accountingStore.Query(t.Context(),
		`SELECT revision, data FROM accounting.outbox
		 WHERE event_type = $1 AND subject = $2 ORDER BY revision`,
		paymentsmodule.LiabilitySettlementChangedEventType, liability)
	if err != nil {
		t.Fatalf("read liability settlement events: %v", err)
	}
	defer rows.Close()
	var events []jp01StoredEvent
	for rows.Next() {
		var event jp01StoredEvent
		if err := rows.Scan(&event.revision, &event.data); err != nil {
			t.Fatalf("scan liability settlement event: %v", err)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate liability settlement events: %v", err)
	}
	return events
}

func jp01ReplaySettlementEvents(t *testing.T, a *app, liability string) {
	t.Helper()
	events := jp01LoadSettlementEvents(t, a, liability)
	if len(events) < 2 || events[0].revision >= events[len(events)-1].revision {
		t.Fatalf("liability settlement events = %+v, want at least two increasing revisions", events)
	}
	latest := events[len(events)-1].data
	oldest := events[0].data
	receiver := paymentsmodule.NewLiabilityFactReceiver(a.services.PaymentsStore, a.pack, a.clock)
	for _, data := range [][]byte{latest, latest, oldest} {
		if err := receiver.Receive(t.Context(), data); err != nil {
			t.Fatalf("redeliver liability settlement event: %v", err)
		}
	}
}

func jp01AssertReplayLeftOneOrder(t *testing.T, a *app, token, account string,
	before paymentsmodule.PaymentOrder,
) {
	t.Helper()
	after := jp01OnlyOrder(t, a, token, account)
	if after.Reference != before.Reference || after.Amount != jp01Amount900 ||
		after.State != paymentsmodule.PaymentOrderStateIssued || after.Revision != before.Revision {
		t.Fatalf("order after replay = %+v, want unchanged %+v", after, before)
	}
}

func jp01AssertComposedOrderExpiry(t *testing.T, a *app, token string,
	standing paymentsmodule.PaymentOrder,
) {
	t.Helper()
	body := journeyBody(t, jp01StepCompose, map[string]any{
		"kind": paymentsmodule.PaymentOrderKindComposed,
		"lines": []any{map[string]any{
			"liability_reference": standing.LiabilityReference, "amount": jp01Amount900,
		}},
	})
	first := jp01PostOrder(t, a, token, body, jp01ComposedKey)
	journeyStatus(t, jp01StepCompose, first, http.StatusCreated)
	composed := journeyDecodeResponse[paymentsmodule.PaymentOrder](t, jp01StepCompose,
		first, http.StatusCreated)
	if composed.Kind != paymentsmodule.PaymentOrderKindComposed ||
		composed.State != paymentsmodule.PaymentOrderStateIssued ||
		composed.Amount != jp01Amount900 || composed.ValidUntil == "" {
		t.Fatalf("composed order = %+v, want issued 900.00 with a validity end", composed)
	}
	replay := jp01PostOrder(t, a, token, body, jp01ComposedKey)
	journeyStatus(t, "T1 replays composed order", replay, http.StatusCreated)
	if snapshotBody(replay) != snapshotBody(first) {
		t.Fatalf("composed idempotent replay differs: first=%s replay=%s", first.Body, replay.Body)
	}
	a.clock.Set(a.clock.Now().AddDate(0, 0, 15))
	jp01RunOrderExpiry(t, a, jp01ExpiryRequest+"-first")
	jp01RunOrderExpiry(t, a, jp01ExpiryRequest+"-second")
	if expired := jp01ReadOrder(t, a, token, composed.Reference); expired.State != paymentsmodule.PaymentOrderStateExpired {
		t.Fatalf("composed order after expiry = %+v, want expired", expired)
	}
	if got := readJSONCount(t, a.store, jp01ExpiredHistorySQL,
		paymentsmodule.PaymentOrderExpiredAction, composed.Reference); got != 1 {
		t.Fatalf("composed order expiry history rows = %d, want 1", got)
	}
	if after := jp01ReadOrder(t, a, token, standing.Reference); after.State != paymentsmodule.PaymentOrderStateIssued ||
		after.Amount != jp01Amount900 {
		t.Fatalf("standing order after expiry job = %+v, want issued 900.00", after)
	}
	jp01AssertLookupProblem(t, a, composed.Reference, http.StatusConflict,
		jp01ReferencePointer, "payment_reference_expired")
}

func jp01PostOrder(t *testing.T, a *app, token, body, key string) httpResult {
	t.Helper()
	resp, err := a.do(t.Context(), http.MethodPost, jp01OrdersPath, token, body, key)
	if err != nil {
		t.Fatalf("post payment order: %v", err)
	}
	return resp
}

func jp01RunOrderExpiry(t *testing.T, a *app, requestID string) {
	t.Helper()
	job := paymentsmodule.OrderExpiry{Store: a.services.PaymentsStore, Pack: a.pack, Clock: a.clock}
	if err := job.RunDaily(t.Context(), requestID); err != nil {
		t.Fatalf("run order expiry %s: %v", requestID, err)
	}
}

func jp01CreateAccountOrder(t *testing.T, a *app, token, account string) string {
	t.Helper()
	body := journeyBody(t, jp01StepAccountOrder, map[string]any{
		"kind": paymentsmodule.PaymentOrderKindAccount, "account_reference": account,
	})
	resp := jp01PostOrder(t, a, token, body, "")
	journeyStatus(t, jp01StepAccountOrder, resp, http.StatusCreated)
	order := journeyDecodeResponse[paymentsmodule.PaymentOrder](t, jp01StepAccountOrder,
		resp, http.StatusCreated)
	if order.Kind != paymentsmodule.PaymentOrderKindAccount ||
		order.State != paymentsmodule.PaymentOrderStateIssued ||
		order.Amount != jp01ZeroAmount || order.AccountReference != account || order.ValidUntil != "" {
		t.Fatalf("account order = %+v, want issued open account order for %s", order, account)
	}
	return order.Reference
}

func jp01AssertAccountOrderValidAfterAYear(t *testing.T, a *app, reference string) {
	t.Helper()
	a.clock.Set(a.clock.Now().AddDate(1, 0, 0))
	jp01RunOrderExpiry(t, a, jp01ExpiryRequest+"-year")
	jp01AssertLookup(t, a, reference, paymentsmodule.PaymentOrderStateIssued,
		countrypack.AmountRuleOpen, jp01ZeroAmount)
}

func jp01AssertLookupRateLimit(t *testing.T, a *app, reference string) {
	t.Helper()
	a.clock.Set(a.clock.Now().Add(time.Minute))
	limit := a.pack.PublicLookup.PerClientPerMinute
	if limit <= 0 {
		t.Fatalf("pack per-client lookup limit = %d, want positive", limit)
	}
	for range limit {
		journeyStatus(t, "public lookup within limit", jp01LookupCall(t, a, reference), http.StatusOK)
	}
	limited := jp01LookupCall(t, a, reference)
	journeyStatus(t, "public lookup over limit", limited, http.StatusTooManyRequests)
	retry, err := strconv.Atoi(limited.Header.Get("Retry-After"))
	if err != nil || retry <= 0 {
		t.Fatalf("Retry-After = %q, want positive seconds", limited.Header.Get("Retry-After"))
	}
}

func jp01Drain(t *testing.T, a *app) {
	t.Helper()
	for range 20 {
		result, err := a.services.DispatchPass(t.Context())
		if err != nil {
			t.Fatalf("delivery pass: %v", err)
		}
		if result.Failed != 0 || result.DeadLettered != 0 {
			t.Fatalf("delivery result = %+v", result)
		}
		if result.Acknowledged == 0 {
			return
		}
	}
	t.Fatal("delivery did not become quiet")
}
