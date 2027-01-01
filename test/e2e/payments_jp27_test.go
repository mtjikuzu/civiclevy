package e2e

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
)

const (
	jp27Label           = "paymentsjp27"
	jp27DueDay          = "2026-12-20"
	jp27MaturityDay     = "2026-12-20"
	jp27ClearingDay     = "2026-12-16"
	jp27ReturnDay       = "2026-12-18"
	jp27Drawer          = "Example Company Ltd"
	jp27DrawerBank      = "example_bank"
	jp27KindPersonal    = "personal"
	jp27KindBank        = "bank"
	jp27Float           = "100.00"
	jp27AmountFirst     = "500.00"
	jp27AmountSecond    = "300.00"
	jp27AmountThird     = "200.00"
	jp27AmountBank      = "150.00"
	jp27AmountBlocked   = "120.00"
	jp27NumberFirst     = "000101"
	jp27NumberSecond    = "000102"
	jp27NumberThird     = "000103"
	jp27NumberBlocked   = "000104"
	jp27NumberBank      = "000105"
	jp27NumberInvalid   = "10A1"
	jp27ReasonFunds     = "insufficient_funds"
	jp27ReasonStopped   = "payment_stopped"
	jp27ReasonSignature = "signature_difference"
	jp27ReasonUnknown   = "not_a_pack_reason"
	jp27Penalty         = "25.00"
	jp27StrikeLimit     = 3
	jp27LineReference   = "CHQ-CLEAR-1"
	jp27LineText        = "Cheque deposit"
	jp27ProblemReports  = `SELECT count(*) FROM payments.payment_problem_report WHERE payment_reference = $1`
	jp27EventCount      = `SELECT count(*) FROM payments.outbox WHERE event_type = $1 AND subject = $2`
	jp27ClearedCount    = `SELECT count(*) FROM payments.outbox WHERE event_type = $1 AND data->>'payment_reference' = $2`
	jp27PaymentMessages = `SELECT count(*) FROM payments.outbox
		WHERE subject LIKE $1 || '%' OR data->>'payment_reference' LIKE $1 || '%'`
	jp27ValueDaySQL = `SELECT COALESCE(min(data->>'value_date'), '') FROM payments.outbox
		WHERE event_type = $1 AND data->>'payment_reference' = $2`
	jp27EventIDSQL = `SELECT COALESCE(min(event_id), '') FROM payments.outbox
		WHERE event_type = $1 AND data->>'payment_reference' = $2`
)

// jp27Cheque is one cheque the journey recorded with the payment it settles.
type jp27Cheque struct {
	Counter paymentsmodule.CounterPayment
	Cheque  paymentsmodule.Cheque
	Part    string
}

type jp27Journey struct {
	t       *testing.T
	a       *app
	party   *a1sParty
	orders  map[string]paymentsmodule.PaymentOrder
	session string
	first   jp27Cheque
	second  jp27Cheque
	third   jp27Cheque
	bank    jp27Cheque
	receipt accounting.ReceiptSummary
}

// jp27Pack enables the cash office with a strike limit of three and lets the
// collections account read camt statements.
func jp27Pack(pack *countrypack.Pack) {
	acceptCamtCollections(pack)
	pack.Payments.CashOffice.Enabled = true
	pack.Payments.CashOffice.StrikeLimit = jp27StrikeLimit
}

func newJP27Journey(t *testing.T) *jp27Journey {
	t.Helper()
	a := startPaymentsApp(t, jp27Label, jp27Pack)
	j := &jp27Journey{
		t: t, a: a, party: a1sRegisterIndividual(t, a),
		orders: map[string]paymentsmodule.PaymentOrder{},
	}
	paymentFamilyDrain(t, a)
	amounts := []string{jp27AmountFirst, jp27AmountSecond, jp27AmountThird, jp27AmountBank, jp27AmountBlocked}
	for i, amount := range amounts {
		j.postLiability("vat_cheque_"+string(rune('a'+i)), amount)
	}
	paymentFamilyDrain(t, a)
	j.readOrders(amounts)
	return j
}

func (j *jp27Journey) postLiability(label, amount string) {
	j.t.Helper()
	money, err := j.a.pack.Money(amount)
	if err != nil {
		j.t.Fatalf("parse liability amount %s: %v", amount, err)
	}
	payload := j.party.vat.firstPosting(label, money.MinorUnits(), jp27DueDay)
	payload["return_type"] = label
	a1sApplyHandoff(j.t, j.a, payload)
}

// readOrders reads the issued payment order of each liability through the
// published order list.
func (j *jp27Journey) readOrders(amounts []string) {
	j.t.Helper()
	path := strings.Replace(paymentsmodule.AccountPaymentOrdersPath, "{account}", j.party.vat.accountRef(), 1)
	orders := journeyDecodeResponse[[]paymentsmodule.PaymentOrder](j.t, "account payment orders",
		journeyCall(j.t, j.a, "account payment orders", http.MethodGet, path, cast.PaymentsOfficer.Token, ""),
		http.StatusOK)
	for _, order := range orders {
		if order.State == paymentsmodule.PaymentOrderStateIssued {
			j.orders[order.Amount] = order
		}
	}
	for _, amount := range amounts {
		if j.orders[amount].Reference == "" {
			j.t.Fatalf("no issued order of %s in %+v", amount, orders)
		}
	}
}

func (j *jp27Journey) order(amount string) string {
	return j.orders[amount].Reference
}

func (j *jp27Journey) setDay(day string) {
	j.t.Helper()
	parsed, err := time.Parse(time.DateOnly, day)
	if err != nil {
		j.t.Fatalf("parse day %s: %v", day, err)
	}
	j.a.clock.Set(parsed.Add(12 * time.Hour))
}

func (j *jp27Journey) count(query string, args ...any) int64 {
	j.t.Helper()
	return readJSONCount(j.t, j.a.services.PaymentsStore, query, args...)
}

// TestJP27ClearAndDishonourCheques follows cheques from the counter through
// the bank's clearing and returns to the ledger, and shows the strike limit.
func TestJP27ClearAndDishonourCheques(t *testing.T) {
	t.Parallel()
	j := newJP27Journey(t)
	j.openTill()
	j.recordFirstCheque()
	j.refusals()
	j.clearFirstCheque()
	j.replayClearing()
	j.dishonourClearedCheque()
	j.dishonourDepositedCheque()
	j.blockDrawer()
	j.ledgerAgreesWithPayments()
}

// openTill prepares a session as SV1 and opens it as CA1. SV1 trying to open
// the session it prepared is refused first.
func (j *jp27Journey) openTill() {
	j.t.Helper()
	till := journeyDecodeResponse[paymentsmodule.Till](j.t, "create till", journeyStepRequest(j.t, j.a,
		"create till", http.MethodPost, paymentsmodule.TillsPath, cast.TillSupervisor.Token,
		paymentsmodule.CreateTillRequest{}), http.StatusCreated)
	path := strings.Replace(paymentsmodule.TillSessionsPath, "{till}", till.Reference, 1)
	prepared := journeyDecodeResponse[paymentsmodule.TillSession](j.t, "prepare till session",
		journeyStepRequest(j.t, j.a, "prepare till session", http.MethodPost, path,
			cast.TillSupervisor.Token, paymentsmodule.PrepareTillSessionRequest{Float: jp27Float}),
		http.StatusCreated)
	opening := strings.Replace(paymentsmodule.TillSessionOpeningPath, "{session}", prepared.Reference, 1)
	j.requireProblem("supervisor opens own session", journeyStepRequest(j.t, j.a, "supervisor opens own session",
		http.MethodPost, opening, cast.TillSupervisor.Token, paymentsmodule.TillSessionTransitionRequest{}),
		http.StatusForbidden, "supervisor_is_cashier", "")
	opened := journeyDecodeResponse[paymentsmodule.TillSession](j.t, "open till session",
		journeyStepRequest(j.t, j.a, "open till session", http.MethodPost, opening, cast.Cashier.Token,
			paymentsmodule.TillSessionTransitionRequest{}), http.StatusOK)
	requireJourneyEqual(j.t, "till session state", opened.State, string(paymentsmodule.TillSessionStateOpen))
	j.session = prepared.Reference
}

func (j *jp27Journey) requireProblem(step string, resp httpResult, status int, reason, pointer string) {
	j.t.Helper()
	problem := journeyProblemResponse(j.t, step, resp, status)
	for _, issue := range problem.Errors {
		if issue.Reason == reason && (pointer == "" || issue.Pointer == pointer) {
			return
		}
	}
	j.t.Fatalf("%s: errors = %+v, want reason %q pointer %q", step, problem.Errors, reason, pointer)
}

type jp27ChequeSpec struct {
	Amount string
	Number string
	Kind   string
}

func (j *jp27Journey) chequeRequest(spec jp27ChequeSpec) paymentsmodule.CounterPaymentRequest {
	return paymentsmodule.CounterPaymentRequest{
		Session: j.session, Mode: countrypack.CashOfficeModeCheque, Amount: spec.Amount,
		Reference: j.order(spec.Amount), Drawer: jp27Drawer, DrawerBank: jp27DrawerBank,
		ChequeNumber: spec.Number, Kind: spec.Kind, MaturityDay: jp27MaturityDay,
	}
}

func (j *jp27Journey) postCheque(step string, spec jp27ChequeSpec) httpResult {
	j.t.Helper()
	return journeyStepRequest(j.t, j.a, step, http.MethodPost, paymentsmodule.CounterPaymentsPath,
		cast.Cashier.Token, j.chequeRequest(spec))
}

// recordCheque records one cheque as CA1 and reads back the register entry
// and the payment it settles.
func (j *jp27Journey) recordCheque(step string, spec jp27ChequeSpec) jp27Cheque {
	j.t.Helper()
	counter := journeyDecodeResponse[paymentsmodule.CounterPayment](j.t, step, j.postCheque(step, spec),
		http.StatusCreated)
	requireJourneyEqual(j.t, step+" payment state", counter.State, paymentsmodule.PaymentStateReceived)
	requireJourneyEqual(j.t, step+" amount", counter.Amount, spec.Amount)
	paymentFamilyDrain(j.t, j.a)
	for _, cheque := range j.register() {
		if cheque.Payment == counter.Reference {
			return jp27Cheque{Counter: counter, Cheque: cheque, Part: counter.Reference + "-1"}
		}
	}
	j.t.Fatalf("%s: cheque register has no cheque for payment %s", step, counter.Reference)
	return jp27Cheque{}
}

func (j *jp27Journey) register() []paymentsmodule.Cheque {
	j.t.Helper()
	return journeyDecodeResponse[[]paymentsmodule.Cheque](j.t, "cheque register", journeyCall(j.t, j.a,
		"cheque register", http.MethodGet, paymentsmodule.ChequesPath, cast.PaymentsOfficer.Token, ""),
		http.StatusOK)
}

func (j *jp27Journey) readCheque(reference string) paymentsmodule.Cheque {
	j.t.Helper()
	path := strings.Replace(paymentsmodule.ChequePath, "{cheque}", reference, 1)
	return journeyDecodeResponse[paymentsmodule.Cheque](j.t, "read cheque", journeyCall(j.t, j.a,
		"read cheque", http.MethodGet, path, cast.PaymentsOfficer.Token, ""), http.StatusOK)
}

// ledgerReceipts reads the receipts the ledger holds for T1's VAT account.
func (j *jp27Journey) ledgerReceipts() []accounting.ReceiptSummary {
	j.t.Helper()
	return jp5AccountReceipts(j.t, j.a, j.party.vat.accountRef())
}

func (j *jp27Journey) requireLedgerReceipts(want int) {
	j.t.Helper()
	requireJourneyEqual(j.t, "receipts the ledger holds", len(j.ledgerReceipts()), want)
}

// Steps 1 and 2: the cheque is recorded at the counter. The payment is
// received, the cheque is registered and deposited, and the ledger knows
// nothing of it.
func (j *jp27Journey) recordFirstCheque() {
	j.t.Helper()
	j.first = j.recordCheque("record first cheque", jp27ChequeSpec{jp27AmountFirst, jp27NumberFirst, jp27KindPersonal})
	cheque := j.first.Cheque
	requireJourneyEqual(j.t, "first cheque state", cheque.State, string(paymentsmodule.ChequeStateDeposited))
	requireJourneyEqual(j.t, "first cheque revision", cheque.Revision, 2)
	requireJourneyEqual(j.t, "first cheque amount", cheque.Amount, jp27AmountFirst)
	requireJourneyEqual(j.t, "first cheque drawer bank", cheque.DrawerBank, jp27DrawerBank)
	requireJourneyEqual(j.t, "first cheque number", cheque.ChequeNumber, jp27NumberFirst)
	payment := jp5ReadPayment(j.t, j.a, j.first.Counter.Reference)
	requireJourneyEqual(j.t, "first payment state", payment.State, paymentsmodule.PaymentStateReceived)
	j.requireLedgerReceipts(0)
	requireJourneyEqual(j.t, "clearing evidence before the bank clears it",
		j.count(jp27ClearedCount, paymentsmodule.PaymentClearedType, j.first.Part), int64(0))
}

// refusals covers the cheque refusals the counter gives before any strike.
func (j *jp27Journey) refusals() {
	j.t.Helper()
	before := len(j.register())
	bad := jp27ChequeSpec{jp27AmountSecond, jp27NumberInvalid, jp27KindPersonal}
	journeyAssertIssue(j.t, "invalid cheque number", j.postCheque("invalid cheque number", bad),
		"/cheque_number", "cheque_number_invalid", "")
	duplicate := jp27ChequeSpec{jp27AmountSecond, jp27NumberFirst, jp27KindPersonal}
	journeyConflict(j.t, "repeated drawer bank and number", j.postCheque("repeated drawer bank and number", duplicate),
		"/cheque_number", "payment_reference_conflict")
	requireJourneyEqual(j.t, "cheques after the refusals", len(j.register()), before)
}

type jp27StatementSpec struct {
	Sequence int
	Amount   int64
	Day      string
	Order    string
	Line     string
}

func (j *jp27Journey) statement(spec jp27StatementSpec) []byte {
	return camt053Statement(j.a.pack, camt053Spec{
		SequenceNo: spec.Sequence, StatementOn: spec.Day, OpeningMinor: 0,
		Lines: []paymentFileLine{{
			Reference: spec.Line, ValueOn: spec.Day, AmountMinor: spec.Amount,
			Text: jp27LineText, CreditorReference: spec.Order,
		}},
	})
}

// Step 3: a statement line presents the cheque. The bank's value day is the
// day the evidence message carries.
func (j *jp27Journey) clearFirstCheque() {
	j.t.Helper()
	j.setDay(jp27ClearingDay)
	content := j.statement(jp27StatementSpec{
		Sequence: 1, Amount: 50000, Day: jp27ClearingDay, Order: j.order(jp27AmountFirst), Line: jp27LineReference,
	})
	loaded := loadBankFile(j.t, j.a, cast.TreasuryOfficer.Token, bankFileAccount, content)
	requireJourneyEqual(j.t, "statement lines", len(loaded.Lines), 1)
	paymentFamilyDrain(j.t, j.a)
	cheque := j.readCheque(j.first.Cheque.Reference)
	requireJourneyEqual(j.t, "cleared cheque state", cheque.State, string(paymentsmodule.ChequeStateCleared))
	payment := jp5ReadPayment(j.t, j.a, j.first.Counter.Reference)
	requireJourneyEqual(j.t, "cleared payment state", payment.State, paymentsmodule.PaymentStateCleared)
	requireJourneyEqual(j.t, "clearing evidence messages",
		j.count(jp27ClearedCount, paymentsmodule.PaymentClearedType, j.first.Part), int64(1))
	requireJourneyEqual(j.t, "evidence value day",
		readJSONString(j.t, j.a.services.PaymentsStore, jp27ValueDaySQL,
			paymentsmodule.PaymentClearedType, j.first.Part), jp27ClearingDay)
	receipts := j.ledgerReceipts()
	requireJourneyEqual(j.t, "receipts the ledger holds", len(receipts), 1)
	j.receipt = receipts[0]
	requireJourneyEqual(j.t, "ledger receipt amount", j.receipt.Amount, jp27AmountFirst)
	requireJourneyEqual(j.t, "ledger receipt state", jp5ReceiptState(j.t, j.a, j.receipt.ReceiptReference), jp5ReceiptApplied)
}

// replayClearing loads the same file again, runs the matching job again and
// delivers the same evidence message again. Nothing new exists.
func (j *jp27Journey) replayClearing() {
	j.t.Helper()
	cleared := j.readCheque(j.first.Cheque.Reference)
	content := j.statement(jp27StatementSpec{
		Sequence: 1, Amount: 50000, Day: jp27ClearingDay, Order: j.order(jp27AmountFirst), Line: jp27LineReference,
	})
	refused := uploadBankFile(j.t, j.a, cast.TreasuryOfficer.Token, bankFileAccount, content, http.StatusConflict)
	journeyConflict(j.t, "reload clearing statement", refused, "/file", jp02AlreadyLoaded)
	if err := j.a.services.PaymentsJobs.RunEvent(j.t.Context(),
		paymentsmodule.BankStatementLoadedEventType, j.a.clock.Now().UTC()); err != nil {
		j.t.Fatalf("rerun bank line matching: %v", err)
	}
	eventID := readJSONString(j.t, j.a.services.PaymentsStore, jp27EventIDSQL,
		paymentsmodule.PaymentClearedType, j.first.Part)
	redeliverOutboxEvent(j.t, j.a, j.a.services.PaymentsStore, "payments.event_delivery", eventID)
	paymentFamilyDrain(j.t, j.a)
	requireJourneyEqual(j.t, "clearing evidence after the replays",
		j.count(jp27ClearedCount, paymentsmodule.PaymentClearedType, j.first.Part), int64(1))
	requireJourneyEqual(j.t, "receipts after the replays", len(j.ledgerReceipts()), 1)
	requireJourneyEqual(j.t, "cheque revision after the replays",
		j.readCheque(j.first.Cheque.Reference).Revision, cleared.Revision)
}

func (j *jp27Journey) dishonour(step, cheque, reason, token string) httpResult {
	j.t.Helper()
	path := strings.Replace(paymentsmodule.ChequeDishonourPath, "{cheque}", cheque, 1)
	return journeyStepRequest(j.t, j.a, step, http.MethodPost, path, token,
		paymentsmodule.ChequeDishonourRequest{Reason: reason})
}

// dishonourRefusals tries the two refusals a dishonour can meet.
func (j *jp27Journey) dishonourRefusals(cheque string) {
	j.t.Helper()
	before := j.readCheque(cheque)
	j.requireProblem("cashier dishonours a cheque", j.dishonour("cashier dishonours a cheque", cheque,
		jp27ReasonFunds, cast.Cashier.Token), http.StatusForbidden, "role_missing", "")
	journeyAssertIssue(j.t, "unknown dishonour reason", j.dishonour("unknown dishonour reason", cheque,
		jp27ReasonUnknown, cast.PaymentsOfficer.Token), "/reason", "dishonour_reason_unknown", "")
	after := j.readCheque(cheque)
	requireJourneyEqual(j.t, "cheque state after the refusals", after.State, before.State)
	requireJourneyEqual(j.t, "cheque revision after the refusals", after.Revision, before.Revision)
}

// Step 4: a later return dishonours the cleared cheque. The event is
// published and Payments reports the problem to the ledger, whose officer
// verifies it and reverses the receipt once.
func (j *jp27Journey) dishonourClearedCheque() {
	j.t.Helper()
	j.setDay(jp27ReturnDay)
	cheque := j.first.Cheque.Reference
	j.dishonourRefusals(cheque)
	answer := journeyDecodeResponse[paymentsmodule.Cheque](j.t, "dishonour cleared cheque",
		j.dishonour("dishonour cleared cheque", cheque, jp27ReasonFunds, cast.PaymentsOfficer.Token), http.StatusOK)
	requireJourneyEqual(j.t, "dishonoured state", answer.State, string(paymentsmodule.ChequeStateDishonoured))
	requireJourneyEqual(j.t, "dishonour reason", answer.Reason, jp27ReasonFunds)
	requireJourneyEqual(j.t, "cheque_dishonoured events",
		j.count(jp27EventCount, paymentsmodule.ChequeDishonouredType, cheque), int64(1))
	requireJourneyEqual(j.t, "reported payment state", jp5ReadPayment(j.t, j.a, j.first.Counter.Reference).State,
		paymentsmodule.PaymentStateReturnReported)
	requireJourneyEqual(j.t, "problem reports to the ledger",
		j.count(jp27ProblemReports, j.first.Counter.Reference), int64(1))
	paymentFamilyDrain(j.t, j.a)
	problem := jp5ProblemForReceipt(j.t, j.a, j.receipt.ReceiptReference)
	requireJourneyEqual(j.t, "ledger problem state", problem.State, jp5ProblemStateReported)
	requireJourneyEqual(j.t, "receipt before verification",
		jp5ReceiptState(j.t, j.a, j.receipt.ReceiptReference), jp5ReceiptApplied)
	attempt := journeyStepRequest(j.t, j.a, "payments officer verifies in ledger", http.MethodPost,
		jp5ProblemPath+problem.ProblemReference+jp5ProblemVerification, cast.PaymentsOfficer.Token,
		map[string]any{"revision": problem.Revision, "decision": "verify"})
	j.requireProblem("payments officer verifies in ledger", attempt, http.StatusForbidden, "role_missing", "")
	verified := jp5VerifyProblem(j.t, j.a, problem.ProblemReference, problem.Revision)
	requireJourneyEqual(j.t, "verified problem state", verified.State, jp5ProblemStateReversed)
	paymentFamilyDrain(j.t, j.a)
	requireJourneyEqual(j.t, "reversed payment state", jp5ReadPayment(j.t, j.a, j.first.Counter.Reference).State,
		paymentsmodule.PaymentStateReversed)
	j.dishonourAgain(cheque)
}

// dishonourAgain repeats the dishonour and asserts nothing new exists.
func (j *jp27Journey) dishonourAgain(cheque string) {
	j.t.Helper()
	repeat := j.dishonour("dishonour again", cheque, jp27ReasonFunds, cast.PaymentsOfficer.Token)
	journeyConflict(j.t, "dishonour again", repeat, "/state", "invalid_state")
	paymentFamilyDrain(j.t, j.a)
	requireJourneyEqual(j.t, "cheque_dishonoured events after repeat",
		j.count(jp27EventCount, paymentsmodule.ChequeDishonouredType, cheque), int64(1))
	requireJourneyEqual(j.t, "problem reports after repeat",
		j.count(jp27ProblemReports, j.first.Counter.Reference), int64(1))
	requireJourneyEqual(j.t, "reversals after repeat",
		jp5ReversalCount(j.t, j.a, j.receipt.ReceiptReference), int64(1))
}

// Step 5: a second cheque is dishonoured while it is only deposited, so it
// is counted and no message is sent to the ledger.
func (j *jp27Journey) dishonourDepositedCheque() {
	j.t.Helper()
	j.second = j.recordCheque("record second cheque",
		jp27ChequeSpec{jp27AmountSecond, jp27NumberSecond, jp27KindPersonal})
	requireJourneyEqual(j.t, "second cheque state", j.second.Cheque.State, string(paymentsmodule.ChequeStateDeposited))
	answer := journeyDecodeResponse[paymentsmodule.Cheque](j.t, "dishonour deposited cheque",
		j.dishonour("dishonour deposited cheque", j.second.Cheque.Reference, jp27ReasonStopped,
			cast.PaymentsOfficer.Token), http.StatusOK)
	requireJourneyEqual(j.t, "dishonoured state", answer.State, string(paymentsmodule.ChequeStateDishonoured))
	paymentFamilyDrain(j.t, j.a)
	requireJourneyEqual(j.t, "cheque_dishonoured events",
		j.count(jp27EventCount, paymentsmodule.ChequeDishonouredType, j.second.Cheque.Reference), int64(1))
	requireJourneyEqual(j.t, "ledger messages about the second payment", j.count(jp27PaymentMessages, j.second.Counter.Reference), int64(0))
	requireJourneyEqual(j.t, "problem reports for the second payment",
		j.count(jp27ProblemReports, j.second.Counter.Reference), int64(0))
	requireJourneyEqual(j.t, "second payment state", jp5ReadPayment(j.t, j.a, j.second.Counter.Reference).State,
		paymentsmodule.PaymentStateReceived)
	j.requireLedgerReceipts(1)
}

// Step 6: a third dishonour inside the window blocks the drawer's personal
// cheques while a bank cheque is still accepted.
func (j *jp27Journey) blockDrawer() {
	j.t.Helper()
	j.third = j.recordCheque("record third cheque",
		jp27ChequeSpec{jp27AmountThird, jp27NumberThird, jp27KindPersonal})
	journeyDecodeResponse[paymentsmodule.Cheque](j.t, "dishonour third cheque",
		j.dishonour("dishonour third cheque", j.third.Cheque.Reference, jp27ReasonSignature,
			cast.PaymentsOfficer.Token), http.StatusOK)
	paymentFamilyDrain(j.t, j.a)
	requireJourneyEqual(j.t, "ledger messages about the third payment", j.count(jp27PaymentMessages, j.third.Counter.Reference), int64(0))
	before := len(j.register())
	blocked := j.postCheque("personal cheque after the third dishonour",
		jp27ChequeSpec{jp27AmountBlocked, jp27NumberBlocked, jp27KindPersonal})
	journeyConflict(j.t, "personal cheque after the third dishonour", blocked, "/mode", "cheque_blocked")
	requireJourneyEqual(j.t, "cheques after the blocked cheque", len(j.register()), before)
	j.bank = j.recordCheque("record bank cheque", jp27ChequeSpec{jp27AmountBank, jp27NumberBank, jp27KindBank})
	requireJourneyEqual(j.t, "bank cheque state", j.bank.Cheque.State, string(paymentsmodule.ChequeStateDeposited))
	requireJourneyEqual(j.t, "ledger messages about the bank cheque", j.count(jp27PaymentMessages, j.bank.Counter.Reference), int64(0))
}

// ledgerAgreesWithPayments compares what Payments shows with the ledger's
// receipt, liability and journal, to the cent.
func (j *jp27Journey) ledgerAgreesWithPayments() {
	j.t.Helper()
	payment := jp5ReadPayment(j.t, j.a, j.first.Counter.Reference)
	receipt := jp5ReceiptDetail(j.t, j.a, j.receipt.ReceiptReference)
	requireJourneyEqual(j.t, "payment state", payment.State, paymentsmodule.PaymentStateReversed)
	requireJourneyEqual(j.t, "ledger receipt state", receipt.State, jp5ProblemStateReversed)
	requireJourneyEqual(j.t, "ledger receipt revision", receipt.Revision, 2)
	requireJourneyEqual(j.t, "ledger receipt amount", receipt.Amount, payment.Amount)
	j.requireLedgerReceipts(1)
	requireJourneyEqual(j.t, "receipt reversals", jp5ReversalCount(j.t, j.a, j.receipt.ReceiptReference), int64(1))
	j.assertPenaltyOnce()
	j.assertLiabilities()
	j.assertCashJournal()
}

func (j *jp27Journey) assertPenaltyOnce() {
	j.t.Helper()
	eventType := accountingcontract.EventType(paymentsmodule.PaymentReversedAction)
	requireJourneyEqual(j.t, "payment_reversed events",
		jp5AccountingOutboxCount(j.t, j.a, eventType, j.first.Part), int64(1))
	requireJourneyEqual(j.t, "dishonour penalty", jp5AccountingOutboxField(j.t, j.a, eventType, j.first.Part,
		"penalty_amount"), jp27Penalty)
	journalRef := jp5AccountingOutboxField(j.t, j.a, eventType, j.first.Part, "journal_reference")
	requireJourneyEqual(j.t, "dishonour penalty entries", jp5JournalPenaltyEntries(
		jp5ReadJournal(j.t, j.a, journalRef), j.receipt.ReceiptReference), 1)
}

// assertLiabilities shows every liability open for its full amount: the
// reversed cheque reopened its liability and no other cheque paid one.
func (j *jp27Journey) assertLiabilities() {
	j.t.Helper()
	for _, amount := range []string{jp27AmountFirst, jp27AmountSecond, jp27AmountThird, jp27AmountBank} {
		liability := jp5ReadLiability(j.t, j.a, j.orders[amount].LiabilityReference)
		requireJourneyEqual(j.t, "liability "+amount+" settlement", liability.Settlement, "open")
		requireJourneyEqual(j.t, "liability "+amount+" open amount", liability.Open, amount)
	}
}

// assertCashJournal shows the collections account holding what the bank
// cleared and then gave back: one debit and one credit of the same amount.
func (j *jp27Journey) assertCashJournal() {
	j.t.Helper()
	path := strings.Replace(accounting.CashJournalPath, "{bank_account}", bankFileAccount, 1)
	journal := journeyDecodeResponse[struct {
		Lines []struct {
			Side   string `json:"side"`
			Amount string `json:"amount"`
		} `json:"lines"`
	}](j.t, "cash journal", journeyCall(j.t, j.a, "cash journal", http.MethodGet, path,
		cast.LedgerMaker.Token, ""), http.StatusOK)
	sides := map[string]int{}
	for _, line := range journal.Lines {
		requireJourneyEqual(j.t, "cash line amount", line.Amount, jp27AmountFirst)
		sides[line.Side]++
	}
	requireJourneyEqual(j.t, "cash journal debits", sides["debit"], 1)
	requireJourneyEqual(j.t, "cash journal credits", sides["credit"], 1)
}
