package e2e

import (
	"fmt"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
)

const (
	jp26Label            = "paymentsjp26"
	jp26Office           = "A"
	jp26OfficeDay        = "2026-12-15"
	jp26DueDay           = "2026-12-20"
	jp26SunsetDay        = "2026-12-16"
	jp26Float            = "50.00"
	jp26FirstAmount      = "100.00"
	jp26SecondAmount     = "120.00"
	jp26ThirdAmount      = "80.00"
	jp26Takings          = "300.00"
	jp26ExpectedCash     = "350.00"
	jp26ShortCount       = "340.00"
	jp26ShortVariance    = "-10.00"
	jp26Difference       = "10.00"
	jp26OverCount        = "60.00"
	jp26DayTakings       = "320.00"
	jp26CashAccount      = "cash"
	jp26BankReceipt      = "DEP-RECEIPT-0001"
	jp26Voucher          = "26AD000001"
	jp26EmptyBody        = "{}"
	jp26StatePrepared    = "prepared"
	jp26StateOpen        = "open"
	jp26StateSuspended   = "suspended"
	jp26StateClosed      = "closed_blind"
	jp26StateReconciled  = "reconciled"
	jp26StateReceived    = "received"
	jp26StateSettled     = "settled"
	jp26PointerSession   = "/session"
	jp26PointerMode      = "/mode"
	jp26PointerState     = "/state"
	jp26PointerSupervis  = "/supervisor"
	jp26StepOpenSecond   = "open the second session"
	jp26StepRead         = "read session"
	jp26StepReconcile    = "reconcile session"
	jp26StepDayClose     = "close office day"
	jp26StepSlipDecide   = "decide deposit slip"
	jp26Cleared          = `SELECT count(*) FROM payments.outbox WHERE event_type = $1`
	jp26ClearedOfPayment = `SELECT count(*) FROM payments.outbox
		WHERE event_type = $1 AND data->>'bank_account' = $2 AND data->>'bank_entry_reference' = $3`
	jp26ClearedAmounts = `SELECT data->>'amount' FROM payments.outbox
		WHERE event_type = $1 AND data->>'bank_account' = $2 ORDER BY id`
	jp26CashOfficeRows = `SELECT (SELECT count(*) FROM payments.till)
		+ (SELECT count(*) FROM payments.till_session) + (SELECT count(*) FROM payments.till_shortage)
		+ (SELECT count(*) FROM payments.counter_payment) + (SELECT count(*) FROM payments.deposit_slip)
		+ (SELECT count(*) FROM payments.cash_office_day)`
	jp26CounterRows  = `SELECT count(*) FROM payments.counter_payment`
	jp26ShortageRows = `SELECT count(*), COALESCE(min(amount), ''), COALESCE(min(cashier), ''),
		COALESCE(min(state), ''), COALESCE(min(voucher_number), '') FROM payments.till_shortage`
	jp26NonTaxReceipts = `SELECT count(*) FROM non_tax_receipt
		WHERE payment_reference = $1 AND bank_account = $2 AND revenue_account = $3 AND amount_minor = $4`
)

// jp26Pack enables the cash office and ends the cheque mode the day after the
// office day so a cheque recorded on that later day is refused.
func jp26Pack(pack *countrypack.Pack) {
	pack.Payments.CashOffice.Enabled = true
	modes := maps.Clone(pack.Payments.CashOffice.Modes)
	modes[countrypack.CashOfficeModeCheque] = countrypack.CashOfficeMode{SunsetDay: jp26SunsetDay}
	pack.Payments.CashOffice.Modes = modes
}

type jp26Journey struct {
	t      *testing.T
	a      *app
	party  *a1sParty
	orders []paymentsmodule.PaymentOrder
	till1  string
	till2  string
	first  paymentsmodule.TillSession
	second paymentsmodule.TillSession
	paid   []paymentsmodule.CounterPayment
}

// TestJP26RunCashOfficeDay follows one cash office day from a blind opening to
// a closed office day, on a pack that first has the cash office switched off.
func TestJP26RunCashOfficeDay(t *testing.T) {
	t.Parallel()
	j := &jp26Journey{t: t, a: startPaymentsApp(t, jp26Label, nil)}
	j.referencePackHasNoCashOffice()
	j.a = restartApp(t, j.a, withRestartPack(jp26Pack))
	j.registerTaxpayer()
	j.openTillBlind()
	j.takeCash()
	j.suspendAndResume()
	j.closeBlindWithShortage()
	j.reconcileClearsPayments()
	j.shortageIsSettled()
	j.secondSessionSurplus()
	j.depositAndCloseDay()
	j.chequeAfterSunset()
	j.ledgerAgreesWithPayments()
}

func (j *jp26Journey) call(step, method, path, token string, body any) httpResult {
	j.t.Helper()
	return journeyStepRequest(j.t, j.a, step, method, path, token, body)
}

func (j *jp26Journey) keyed(step, path, token string, body any, key string) httpResult {
	j.t.Helper()
	resp, err := j.a.do(j.t.Context(), http.MethodPost, path, token, journeyBody(j.t, step, body), key)
	if err != nil {
		j.t.Fatalf("%s: %v", step, err)
	}
	return resp
}

func (j *jp26Journey) payments(query string, args ...any) int64 {
	j.t.Helper()
	return readJSONCount(j.t, j.a.services.PaymentsStore, query, args...)
}

func (j *jp26Journey) cleared() int64 {
	j.t.Helper()
	return j.payments(jp26Cleared, paymentsmodule.PaymentClearedType)
}

func sessionPath(pattern, session string) string {
	return strings.Replace(pattern, "{session}", session, 1)
}

// Step 1: on the reference pack every cash office route answers 404 and no
// cash office table has a row.
func (j *jp26Journey) referencePackHasNoCashOffice() {
	j.t.Helper()
	sessionRoute := sessionPath(paymentsmodule.TillSessionOpeningPath, "tillsession-none")
	slipRoute := strings.Replace(paymentsmodule.DepositSlipDecisionPath, "{slip}", "depositslip-none", 1)
	dayRoute := strings.NewReplacer("{office}", jp26Office, "{day}", jp26OfficeDay).
		Replace(paymentsmodule.CashOfficeDayClosePath)
	for _, route := range []struct{ step, path, token string }{
		{"create till", paymentsmodule.TillsPath, cast.TillSupervisor.Token},
		{"open session", sessionRoute, cast.Cashier.Token},
		{"counter payment", paymentsmodule.CounterPaymentsPath, cast.Cashier.Token},
		{"cash office payment", paymentsmodule.CashOfficePaymentsPath, cast.Cashier.Token},
		{"prepare deposit slip", paymentsmodule.DepositSlipsPath, cast.TillSupervisor.Token},
		{"decide deposit slip", slipRoute, cast.TillSupervisor2.Token},
		{jp26StepDayClose, dayRoute, cast.TillSupervisor.Token},
	} {
		resp := j.call(route.step+" on the reference pack", http.MethodPost, route.path, route.token, struct{}{})
		journeyProblem(j.t, route.step+" on the reference pack", resp, http.StatusNotFound)
	}
	requireJourneyEqual(j.t, "cash office rows on the reference pack", j.payments(jp26CashOfficeRows), int64(0))
}

// registerTaxpayer gives T1 three liabilities and reads the payment order each
// one was issued, which is the reference a counter payment is made against.
func (j *jp26Journey) registerTaxpayer() {
	j.t.Helper()
	j.party = a1sRegisterIndividual(j.t, j.a)
	paymentFamilyDrain(j.t, j.a)
	for _, amount := range []string{jp26FirstAmount, jp26SecondAmount, jp26ThirdAmount} {
		money, err := j.a.pack.Money(amount)
		if err != nil {
			j.t.Fatalf("parse liability amount %s: %v", amount, err)
		}
		payload := j.party.vat.firstPosting("vat_"+amount, money.MinorUnits(), jp26DueDay)
		payload["return_type"] = "vat_" + amount
		a1sApplyHandoff(j.t, j.a, payload)
	}
	paymentFamilyDrain(j.t, j.a)
	path := strings.Replace(paymentsmodule.AccountPaymentOrdersPath, "{account}", j.party.vat.accountRef(), 1)
	orders := journeyDecodeResponse[[]paymentsmodule.PaymentOrder](j.t, "account payment orders",
		j.call("account payment orders", http.MethodGet, path, cast.PaymentsOfficer.Token, nil), http.StatusOK)
	byAmount := map[string]paymentsmodule.PaymentOrder{}
	for _, order := range orders {
		if order.State == paymentsmodule.PaymentOrderStateIssued {
			byAmount[order.Amount] = order
		}
	}
	for _, amount := range []string{jp26FirstAmount, jp26SecondAmount, jp26ThirdAmount} {
		if byAmount[amount].Reference == "" {
			j.t.Fatalf("no issued order of %s in %+v", amount, orders)
		}
		j.orders = append(j.orders, byAmount[amount])
	}
}

func (j *jp26Journey) createTill() string {
	j.t.Helper()
	till := journeyDecodeResponse[paymentsmodule.Till](j.t, "create till",
		j.call("create till", http.MethodPost, paymentsmodule.TillsPath,
			cast.TillSupervisor.Token, struct{}{}), http.StatusCreated)
	requireJourneyEqual(j.t, "till office", till.Office, jp26Office)
	return till.Reference
}

func (j *jp26Journey) prepareSession(till string) httpResult {
	j.t.Helper()
	path := strings.Replace(paymentsmodule.TillSessionsPath, "{till}", till, 1)
	return j.call("prepare session", http.MethodPost, path, cast.TillSupervisor.Token,
		paymentsmodule.PrepareTillSessionRequest{Float: jp26Float})
}

func (j *jp26Journey) readSession(session, token string) (paymentsmodule.TillSession, httpResult) {
	j.t.Helper()
	resp := j.call(jp26StepRead, http.MethodGet, sessionPath(paymentsmodule.TillSessionPath, session), token, nil)
	return journeyDecodeResponse[paymentsmodule.TillSession](j.t, jp26StepRead, resp, http.StatusOK), resp
}

func (j *jp26Journey) move(step, pattern, session, token string, body any) httpResult {
	j.t.Helper()
	return j.call(step, http.MethodPost, sessionPath(pattern, session), token, body)
}

func (j *jp26Journey) requireSession(session, token, state string) paymentsmodule.TillSession {
	j.t.Helper()
	view, _ := j.readSession(session, token)
	requireJourneyEqual(j.t, "session state", view.State, state)
	return view
}

func (j *jp26Journey) requireRefusal(step string, resp httpResult, status int, pointer, reason string) {
	j.t.Helper()
	journeyRequireProblemIssue(j.t, step, resp, status, pointer, reason)
}

// Step 2, with the two conflicts a second till and a second session refuse.
func (j *jp26Journey) openTillBlind() {
	j.t.Helper()
	j.till1 = j.createTill()
	j.first = journeyDecodeResponse[paymentsmodule.TillSession](j.t, "prepare session",
		j.prepareSession(j.till1), http.StatusCreated)
	requireJourneyEqual(j.t, "prepared session state", j.first.State, jp26StatePrepared)
	requireJourneyEqual(j.t, "prepared session float", j.first.Float, jp26Float)

	opened := journeyDecodeResponse[paymentsmodule.TillSession](j.t, "open session",
		j.move("open session", paymentsmodule.TillSessionOpeningPath, j.first.Reference,
			cast.Cashier.Token, struct{}{}), http.StatusOK)
	requireJourneyEqual(j.t, "opened session state", opened.State, jp26StateOpen)
	cashierView, raw := j.readSession(j.first.Reference, cast.Cashier.Token)
	if cashierView.Float != "" || cashierView.ExpectedCash != "" ||
		strings.Contains(string(raw.Body), `"float"`) || strings.Contains(string(raw.Body), "expected_cash") {
		j.t.Fatalf("cashier read shows the float: %s", raw.Body)
	}
	requireJourneyEqual(j.t, "supervisor float", j.requireSession(j.first.Reference,
		cast.TillSupervisor.Token, jp26StateOpen).Float, jp26Float)

	j.requireRefusal("second session on the till", j.prepareSession(j.till1), http.StatusConflict,
		"/till", string(domain.ReasonTillAlreadyOpen))
	j.till2 = j.createTill()
	j.second = journeyDecodeResponse[paymentsmodule.TillSession](j.t, "prepare the second session",
		j.prepareSession(j.till2), http.StatusCreated)
	j.requireRefusal("second open till for the cashier", j.move(jp26StepOpenSecond,
		paymentsmodule.TillSessionOpeningPath, j.second.Reference, cast.Cashier.Token, struct{}{}),
		http.StatusConflict, "/cashier", string(domain.ReasonCashierHasOpenTill))
}

func (j *jp26Journey) cashPayment(session, reference, amount string) paymentsmodule.CounterPaymentRequest {
	return paymentsmodule.CounterPaymentRequest{
		Session: session, Mode: countrypack.CashOfficeModeCash, Amount: amount, Reference: reference,
	}
}

// Step 3: three cash payments are received, none cleared, and the expected
// cash is the float plus the takings.
func (j *jp26Journey) takeCash() {
	j.t.Helper()
	for i, order := range j.orders {
		step := "counter payment " + order.Amount
		key := fmt.Sprintf("jp26-counter-%d", i)
		resp := j.keyed(step, paymentsmodule.CounterPaymentsPath, cast.Cashier.Token,
			j.cashPayment(j.first.Reference, order.Reference, order.Amount), key)
		payment := journeyDecodeResponse[paymentsmodule.CounterPayment](j.t, step, resp, http.StatusCreated)
		requireJourneyEqual(j.t, step+" state", payment.State, jp26StateReceived)
		requireJourneyEqual(j.t, step+" amount", payment.Amount, order.Amount)
		j.paid = append(j.paid, payment)
		if i == 0 {
			j.replayCounterPayment(key, order, resp)
		}
	}
	requireJourneyEqual(j.t, "counter payments", j.payments(jp26CounterRows), int64(3))
	requireJourneyEqual(j.t, "expected cash", j.requireSession(j.first.Reference,
		cast.TillSupervisor.Token, jp26StateOpen).ExpectedCash, jp26ExpectedCash)
	requireJourneyEqual(j.t, "evidence before reconciliation", j.cleared(), int64(0))
	j.requireRefusal("supervisor records a payment", j.call("supervisor payment", http.MethodPost,
		paymentsmodule.CounterPaymentsPath, cast.TillSupervisor.Token,
		j.cashPayment(j.first.Reference, j.orders[0].Reference, jp26FirstAmount)),
		http.StatusForbidden, jp26PointerSupervis, string(domain.ReasonSupervisorIsCashier))
}

// replayCounterPayment sends the first payment again with its key: the answer
// is the same and nothing new is stored.
func (j *jp26Journey) replayCounterPayment(key string, order paymentsmodule.PaymentOrder, first httpResult) {
	j.t.Helper()
	again := j.keyed("replayed counter payment", paymentsmodule.CounterPaymentsPath, cast.Cashier.Token,
		j.cashPayment(j.first.Reference, order.Reference, order.Amount), key)
	requireJourneyEqual(j.t, "replayed status", again.Status, first.Status)
	requireJourneyEqual(j.t, "replayed answer", string(again.Body), string(first.Body))
	requireJourneyEqual(j.t, "counter payments after the replay", j.payments(jp26CounterRows), int64(1))
}

// Step 4: a suspended session takes no payment and resumes as open.
func (j *jp26Journey) suspendAndResume() {
	j.t.Helper()
	suspended := journeyDecodeResponse[paymentsmodule.TillSession](j.t, "suspend session",
		j.move("suspend session", paymentsmodule.TillSessionSuspensionPath, j.first.Reference,
			cast.Cashier.Token, struct{}{}), http.StatusOK)
	requireJourneyEqual(j.t, "suspended state", suspended.State, jp26StateSuspended)
	j.requireRefusal("payment at a suspended session", j.call("suspended payment", http.MethodPost,
		paymentsmodule.CounterPaymentsPath, cast.Cashier.Token,
		j.cashPayment(j.first.Reference, j.orders[0].Reference, jp26FirstAmount)),
		http.StatusConflict, jp26PointerSession, string(domain.ReasonTillNotOpen))
	resumed := journeyDecodeResponse[paymentsmodule.TillSession](j.t, "resume session",
		j.move("resume session", paymentsmodule.TillSessionResumptionPath, j.first.Reference,
			cast.Cashier.Token, struct{}{}), http.StatusOK)
	requireJourneyEqual(j.t, "resumed state", resumed.State, jp26StateOpen)
}

// Step 5: the cashier counts blind and the shortage stands against them.
func (j *jp26Journey) closeBlindWithShortage() {
	j.t.Helper()
	j.requireRefusal("close without a count", j.move("close without a count",
		paymentsmodule.TillSessionClosePath, j.first.Reference, cast.Cashier.Token, struct{}{}),
		http.StatusUnprocessableEntity, "/counted_cash", string(domain.ReasonCountRequired))
	resp := j.move("close blind", paymentsmodule.TillSessionClosePath, j.first.Reference, cast.Cashier.Token,
		paymentsmodule.CloseTillSessionRequest{CountedCash: jp26ShortCount})
	closed := journeyDecodeResponse[paymentsmodule.TillSession](j.t, "close blind", resp, http.StatusOK)
	requireJourneyEqual(j.t, "closed state", closed.State, jp26StateClosed)
	requireJourneyEqual(j.t, "counted cash", closed.CountedCash, jp26ShortCount)
	if closed.Variance != "" || closed.ExpectedCash != "" || strings.Contains(string(resp.Body), "variance") {
		j.t.Fatalf("blind close answer shows the variance: %s", resp.Body)
	}
	supervisor := j.requireSession(j.first.Reference, cast.TillSupervisor.Token, jp26StateClosed)
	requireJourneyEqual(j.t, "variance", supervisor.Variance, jp26ShortVariance)
	requireJourneyEqual(j.t, "expected cash at close", supervisor.ExpectedCash, jp26ExpectedCash)
	j.requireShortage("open", "")
	requireJourneyEqual(j.t, "evidence before reconciliation", j.cleared(), int64(0))
}

// requireShortage reads the one shortage of 10.00 that stands against CA1.
func (j *jp26Journey) requireShortage(state, voucher string) {
	j.t.Helper()
	var count int64
	var amount, cashier, gotState, gotVoucher string
	err := j.a.services.PaymentsStore.QueryRow(j.t.Context(), jp26ShortageRows).
		Scan(&count, &amount, &cashier, &gotState, &gotVoucher)
	if err != nil {
		j.t.Fatalf("read shortages: %v", err)
	}
	want := []any{int64(1), jp26Difference, "principal-" + cast.Cashier.Token, state, voucher}
	got := []any{count, amount, cashier, gotState, gotVoucher}
	for i := range want {
		requireJourneyEqual(j.t, fmt.Sprintf("shortage field %d", i), got[i], want[i])
	}
}

func (j *jp26Journey) reconcile(session string, body paymentsmodule.ReconcileTillSessionRequest) paymentsmodule.TillSession {
	j.t.Helper()
	resp := j.move(jp26StepReconcile, paymentsmodule.TillSessionReconciliationPath, session,
		cast.TillSupervisor.Token, body)
	view := journeyDecodeResponse[paymentsmodule.TillSession](j.t, jp26StepReconcile, resp, http.StatusOK)
	requireJourneyEqual(j.t, "reconciled state", view.State, jp26StateReconciled)
	paymentFamilyDrain(j.t, j.a)
	return view
}

// Step 6: reconciliation clears the three payments into the cash on hand
// account and the ledger issues their receipts. A second reconciliation is
// refused and sends nothing.
func (j *jp26Journey) reconcileClearsPayments() {
	j.t.Helper()
	view := j.reconcile(j.first.Reference, paymentsmodule.ReconcileTillSessionRequest{VoucherNumber: jp26Voucher})
	requireJourneyEqual(j.t, "reconciled by", view.ReconciledBy, "principal-"+cast.TillSupervisor.Token)
	for i, payment := range j.paid {
		path := strings.Replace(paymentsmodule.PaymentPath, "{payment}", payment.Reference, 1)
		read := journeyDecodeResponse[paymentsmodule.Payment](j.t, "read payment",
			j.call("read payment", http.MethodGet, path, cast.PaymentsOfficer.Token, nil), http.StatusOK)
		requireJourneyEqual(j.t, "payment state", read.State, paymentsmodule.PaymentStateCleared)
		requireJourneyEqual(j.t, "payment account", read.BankAccount, jp26CashAccount)
		requireJourneyEqual(j.t, "evidence messages of "+j.orders[i].Amount,
			j.payments(jp26ClearedOfPayment, paymentsmodule.PaymentClearedType, jp26CashAccount, payment.Reference),
			int64(1))
	}
	j.requireReceipts()
	evidence := j.cleared()
	requireJourneyEqual(j.t, "evidence after reconciliation", evidence, int64(4))
	j.requireRefusal("second reconciliation", j.move(jp26StepReconcile, paymentsmodule.TillSessionReconciliationPath,
		j.first.Reference, cast.TillSupervisor.Token, paymentsmodule.ReconcileTillSessionRequest{}),
		http.StatusConflict, jp26PointerState, string(domain.ReasonInvalidState))
	paymentFamilyDrain(j.t, j.a)
	requireJourneyEqual(j.t, "evidence after the second reconciliation", j.cleared(), evidence)
}

// requireReceipts reads the receipts T1's account holds and the liabilities
// they settled.
func (j *jp26Journey) requireReceipts() {
	j.t.Helper()
	path := strings.Replace(accounting.AccountReceiptsPath, "{account}", j.party.vat.accountRef(), 1)
	receipts := journeyDecodeResponse[[]accounting.ReceiptSummary](j.t, "account receipts",
		j.call("account receipts", http.MethodGet, path, cast.LedgerMaker.Token, nil), http.StatusOK)
	requireJourneyEqual(j.t, "receipts issued", len(receipts), len(j.orders))
	amounts := map[string]bool{}
	for _, receipt := range receipts {
		requireJourneyEqual(j.t, "receipt account", receipt.BankAccount, jp26CashAccount)
		amounts[receipt.Amount] = true
	}
	for _, order := range j.orders {
		if !amounts[order.Amount] {
			j.t.Fatalf("no receipt of %s in %+v", order.Amount, receipts)
		}
		liability := journeyDecodeResponse[struct {
			Settlement string `json:"settlement"`
			Open       string `json:"open"`
		}](j.t, "read liability", j.call("read liability", http.MethodGet,
			strings.Replace(accounting.LiabilityPath, "{liability}", order.LiabilityReference, 1),
			cast.LedgerMaker.Token, nil), http.StatusOK)
		requireJourneyEqual(j.t, "liability settlement", liability.Settlement, jp26StateSettled)
		requireJourneyEqual(j.t, "liability open amount", liability.Open, "0.00")
	}
}

// requireNonTaxReceipt counts the non-tax receipts the ledger issued for one
// evidence reference on the cash on hand account with the pack's code.
func (j *jp26Journey) requireNonTaxReceipt(reference, code string) {
	j.t.Helper()
	revenue, ok := j.a.pack.RevenueAccount(code)
	if !ok {
		j.t.Fatalf("pack code %q has no revenue account", code)
	}
	money, err := j.a.pack.Money(jp26Difference)
	if err != nil {
		j.t.Fatalf("parse %s: %v", jp26Difference, err)
	}
	got := readJSONCount(j.t, j.a.accountingStore, jp26NonTaxReceipts, reference, jp26CashAccount,
		revenue, money.MinorUnits())
	requireJourneyEqual(j.t, "non-tax receipts of "+reference, got, int64(1))
}

// Step 7: the shortage was settled by a non-tax payment with the recovery code.
func (j *jp26Journey) shortageIsSettled() {
	j.t.Helper()
	j.requireShortage(jp26StateSettled, jp26Voucher)
	j.requireNonTaxReceipt("tillrecovery-"+j.first.Reference, j.a.pack.CashOfficeRecoveryCode())
}

// Step 8: a second session counts 10.00 over and one surplus receipt follows.
// The office day cannot close while that session is closed blind.
func (j *jp26Journey) secondSessionSurplus() {
	j.t.Helper()
	opened := journeyDecodeResponse[paymentsmodule.TillSession](j.t, jp26StepOpenSecond,
		j.move(jp26StepOpenSecond, paymentsmodule.TillSessionOpeningPath, j.second.Reference,
			cast.Cashier.Token, struct{}{}), http.StatusOK)
	requireJourneyEqual(j.t, "second session state", opened.State, jp26StateOpen)
	closed := journeyDecodeResponse[paymentsmodule.TillSession](j.t, "close the second session",
		j.move("close the second session", paymentsmodule.TillSessionClosePath, j.second.Reference,
			cast.Cashier.Token, paymentsmodule.CloseTillSessionRequest{CountedCash: jp26OverCount}), http.StatusOK)
	requireJourneyEqual(j.t, "second closed state", closed.State, jp26StateClosed)
	requireJourneyEqual(j.t, "second variance", j.requireSession(j.second.Reference,
		cast.TillSupervisor.Token, jp26StateClosed).Variance, jp26Difference)
	j.requireRefusal("day close with a session closed blind", j.closeDay(cast.TillSupervisor.Token),
		http.StatusConflict, "/sessions", string(domain.ReasonTillNotReconciled))
	j.reconcile(j.second.Reference, paymentsmodule.ReconcileTillSessionRequest{})
	j.requireNonTaxReceipt("tillsurplus-"+j.second.Reference, j.a.pack.CashOfficeSurplusCode())
}

func (j *jp26Journey) closeDay(token string) httpResult {
	j.t.Helper()
	path := strings.NewReplacer("{office}", jp26Office, "{day}", jp26OfficeDay).
		Replace(paymentsmodule.CashOfficeDayClosePath)
	return j.call(jp26StepDayClose, http.MethodPost, path, token, struct{}{})
}

func (j *jp26Journey) decideSlip(slip, token string) httpResult {
	j.t.Helper()
	path := strings.Replace(paymentsmodule.DepositSlipDecisionPath, "{slip}", slip, 1)
	return j.call(jp26StepSlipDecide, http.MethodPost, path, token,
		paymentsmodule.DepositSlipDecisionRequest{Decision: paymentsmodule.DepositSlipDecisionApprove})
}

// Step 9: a deposit slip needs a second supervisor and a bank receipt before
// the office day closes.
func (j *jp26Journey) depositAndCloseDay() {
	j.t.Helper()
	slip := journeyDecodeResponse[paymentsmodule.DepositSlip](j.t, "prepare deposit slip",
		j.call("prepare deposit slip", http.MethodPost, paymentsmodule.DepositSlipsPath, cast.TillSupervisor.Token,
			paymentsmodule.CreateDepositSlipRequest{Day: jp26OfficeDay, Mode: countrypack.CashOfficeModeCash}),
		http.StatusCreated)
	requireJourneyEqual(j.t, "slip amount", slip.Amount, jp26Takings)
	requireJourneyEqual(j.t, "slip payments", slip.PaymentCount, 3)
	requireJourneyEqual(j.t, "slip state", slip.State, paymentsmodule.DepositSlipStatePrepared)
	j.requireRefusal("slip approved by its preparer", j.decideSlip(slip.Reference, cast.TillSupervisor.Token),
		http.StatusForbidden, "/prepared_by", string(domain.ReasonPreparerIsApprover))
	approved := journeyDecodeResponse[paymentsmodule.DepositSlip](j.t, jp26StepSlipDecide,
		j.decideSlip(slip.Reference, cast.TillSupervisor2.Token), http.StatusOK)
	requireJourneyEqual(j.t, "approved slip state", approved.State, paymentsmodule.DepositSlipStateApproved)
	j.requireRefusal("day close with no bank receipt", j.closeDay(cast.TillSupervisor.Token),
		http.StatusConflict, "/slips", string(domain.ReasonDepositReceiptMissing))
	receiptPath := strings.Replace(paymentsmodule.DepositSlipBankReceiptPath, "{slip}", slip.Reference, 1)
	receipted := journeyDecodeResponse[paymentsmodule.DepositSlip](j.t, "capture bank receipt",
		j.call("capture bank receipt", http.MethodPost, receiptPath, cast.TillSupervisor.Token,
			paymentsmodule.DepositSlipBankReceiptRequest{BankReceipt: jp26BankReceipt}), http.StatusOK)
	requireJourneyEqual(j.t, "receipted slip state", receipted.State, paymentsmodule.DepositSlipStateReceipted)
	requireJourneyEqual(j.t, "slip bank receipt", receipted.BankReceipt, jp26BankReceipt)
	day := journeyDecodeResponse[paymentsmodule.CashOfficeDay](j.t, jp26StepDayClose,
		j.closeDay(cast.TillSupervisor.Token), http.StatusOK)
	requireJourneyEqual(j.t, "office day state", day.State, paymentsmodule.CashOfficeDayStateClosed)
	requireJourneyEqual(j.t, "office day sessions", day.SessionCount, 2)
	requireJourneyEqual(j.t, "office day slips", day.SlipCount, 1)
}

// chequeAfterSunset records a cheque on the day after the mode ended.
func (j *jp26Journey) chequeAfterSunset() {
	j.t.Helper()
	j.a.clock.Set(time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC))
	request := j.cashPayment(j.second.Reference, j.orders[0].Reference, jp26FirstAmount)
	request.Mode = countrypack.CashOfficeModeCheque
	j.requireRefusal("cheque after the sunset", j.call("cheque after the sunset", http.MethodPost,
		paymentsmodule.CounterPaymentsPath, cast.Cashier.Token, request),
		http.StatusConflict, jp26PointerMode, string(domain.ReasonModeSunset))
}

// sumMinor adds amounts at the pack scale and formats the total.
func (j *jp26Journey) sumMinor(amounts []string) string {
	j.t.Helper()
	var total int64
	for _, amount := range amounts {
		money, err := j.a.pack.Money(amount)
		if err != nil {
			j.t.Fatalf("parse %s: %v", amount, err)
		}
		total += money.MinorUnits()
	}
	money, err := domain.NewMoney(j.a.pack.Currency, j.a.pack.FractionalDigits, total)
	if err != nil {
		j.t.Fatalf("format total: %v", err)
	}
	return money.String()
}

func (j *jp26Journey) clearedCashAmounts() []string {
	j.t.Helper()
	rows, err := j.a.services.PaymentsStore.Query(j.t.Context(), jp26ClearedAmounts,
		paymentsmodule.PaymentClearedType, jp26CashAccount)
	if err != nil {
		j.t.Fatalf("read cleared amounts: %v", err)
	}
	defer rows.Close()
	var amounts []string
	for rows.Next() {
		var amount string
		if err := rows.Scan(&amount); err != nil {
			j.t.Fatalf("scan cleared amount: %v", err)
		}
		amounts = append(amounts, amount)
	}
	if err := rows.Err(); err != nil {
		j.t.Fatalf("read cleared amounts: %v", err)
	}
	return amounts
}

// ledgerAgreesWithPayments compares what Payments sent for the cash on hand
// account with the ledger's cash journal for it, to the cent.
func (j *jp26Journey) ledgerAgreesWithPayments() {
	j.t.Helper()
	paid := j.clearedCashAmounts()
	path := strings.Replace(accounting.CashJournalPath, "{bank_account}", jp26CashAccount, 1)
	journal := journeyDecodeResponse[struct {
		Lines []struct {
			Side   string `json:"side"`
			Amount string `json:"amount"`
		} `json:"lines"`
	}](j.t, "cash journal", j.call("cash journal", http.MethodGet, path, cast.LedgerMaker.Token, nil),
		http.StatusOK)
	var booked []string
	for _, line := range journal.Lines {
		requireJourneyEqual(j.t, "cash line side", line.Side, "debit")
		booked = append(booked, line.Amount)
	}
	requireJourneyEqual(j.t, "cash lines", len(booked), len(paid))
	requireJourneyEqual(j.t, "payments total", j.sumMinor(paid), jp26DayTakings)
	requireJourneyEqual(j.t, "ledger total", j.sumMinor(booked), j.sumMinor(paid))
}
