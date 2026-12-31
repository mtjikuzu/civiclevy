package e2e

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
)

const (
	jp5Label                  = "paymentsjp05"
	jp5ValueDay               = "2026-12-15"
	jp5StatementDay           = "2026-12-15"
	jp5DueDay                 = "2027-01-20"
	jp5OpeningBalance         = int64(1000000)
	jp5FullAmount             = "1200.00"
	jp5SplitAmount            = "1000.00"
	jp5VATPartAmount          = "700.00"
	jp5IncomePartAmount       = "300.00"
	jp5PenaltyAmount          = "25.00"
	jp5ReturnReason           = "AC01"
	jp5ReturnFirst            = "vat_bank_return_one"
	jp5ReturnSecond           = "vat_bank_return_two"
	jp5ReturnThird            = "vat_bank_return_three"
	jp5ReturnFourth           = "vat_bank_return_four"
	jp5ReturnSplitVAT         = "vat_bank_return_split"
	jp5ReturnSplitIncome      = "income_bank_return_split"
	jp5ReturnPending          = "vat_bank_return_pending"
	jp5CreditFirst            = "CR-FIRST"
	jp5CreditSecond           = "CR-SECOND"
	jp5CreditThird            = "CR-THIRD"
	jp5CreditFourth           = "CR-FOURTH"
	jp5CreditSplit            = "CR-SPLIT"
	jp5ReturnLineFirst        = "RET-FIRST"
	jp5ReturnLineFirstAgain   = "RET-FIRST-AGAIN"
	jp5ReturnLineSecond       = "RET-SECOND"
	jp5ReturnLineSplit        = "RET-SPLIT"
	jp5ReturnLineThird        = "RET-THIRD"
	jp5NotificationPending    = "NTF-PENDING"
	jp5ProblemPath            = "/api/v1/problem-payments/"
	jp5ProblemVerification    = "/verification"
	jp5ProblemStateReported   = "reported"
	jp5ProblemStateReversed   = "reversed"
	jp5ReceiptApplied         = "applied"
	jp5ProblemStateClosed     = "closed"
	jp5ReasonClose            = "Bank confirmed the payment cleared."
	jp5AccountingDeliveryDest = "payments-ledger-outcomes"
	jp5ReversedEventPrefix    = "payment-reversed:"
	jp5ClosedEventPrefix      = "payment-problem-closed:"
	jp5NotifiedEventPrefix    = "payment-return-notified:"
)

type jp5Run struct {
	t           *testing.T
	a           *app
	vat         *a1sRegistration
	income      *a1sRegistration
	vatAccount  string
	incomeAcct  string
	books       *jp5Books
	liabilities map[string]string
	orders      map[string]string
	splitOrder  string
}

type jp5Books struct {
	sequence int
	balance  int64
}

type jp5Cleared struct {
	payment     paymentsmodule.Payment
	receipts    []accounting.ReceiptSummary
	creditEntry string
	order       string
	returnLine  string
	problem     jp5Problem
}

type jp5Liability struct {
	LiabilityReference string `json:"liability_reference"`
	OriginReference    string `json:"origin_reference"`
	Settlement         string `json:"settlement"`
	Open               string `json:"open"`
	Components         []struct {
		Component string `json:"component"`
		Open      string `json:"open"`
	} `json:"components"`
}

type jp5Problem struct {
	ProblemReference string `json:"problem_reference"`
	Receipt          string `json:"receipt_reference"`
	PaymentReference string `json:"payment_reference"`
	Class            string `json:"class"`
	SourceParty      string `json:"source_party"`
	ReportedBy       string `json:"reported_by"`
	DecidedBy        string `json:"decided_by"`
	ClosedBy         string `json:"closed_by"`
	State            string `json:"state"`
	Reason           string `json:"reason"`
	Revision         int    `json:"revision"`
}

type jp5Journal struct {
	Reference string `json:"journal_reference"`
	Entries   []struct {
		Kind              string `json:"kind"`
		BusinessReference string `json:"business_reference"`
	} `json:"entries"`
}

func TestJP05BankReturnReversesClearedPaymentOnce(t *testing.T) {
	t.Parallel()
	run := newJP5Run(t)
	first := run.reverseOnce()
	second := run.mismatchedReturnWaitsForOfficer()
	split := run.splitReturnReversesWhenBothArrive()
	run.verifyFirstReceipt(first)
	third := run.closeWithoutReversal()
	run.manualReportReversedByOfficer()
	run.assertRefusals()
	run.assertReplays(first, third)
	run.assertLedger(first, second, split)
}

func newJP5Run(t *testing.T) *jp5Run {
	t.Helper()
	a := startPaymentsApp(t, jp5Label, func(pack *countrypack.Pack) {
		acceptCamtCollections(pack)
		pack.Accounting.BankReconciliation.BankReturnVerifies = true
	})
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{
		Kind: "organisation", Applicant: cast.Taxpayer.Token, Checker: testTokenCheckerA,
	})
	party := &a1sParty{
		t: t, a: a, owner: cast.Taxpayer.Token, tin: fx.TIN,
		taxpayerRef: readJSONString(t, a.store, `SELECT reference FROM taxpayer WHERE tin = $1`, fx.TIN),
	}
	vat := a1sActivateType(party, a1sVAT, "vat_monthly")
	party.vat = vat
	income := a1sActivateType(party, a1sIncomeTax, "income_annual")
	paymentFamilyDrain(t, a)
	run := &jp5Run{
		t: t, a: a, vat: vat, income: income,
		vatAccount: vat.accountRef(), incomeAcct: income.accountRef(),
		books:       &jp5Books{balance: jp5OpeningBalance},
		liabilities: map[string]string{}, orders: map[string]string{},
	}
	run.seedLiabilities()
	return run
}

func (r *jp5Run) seedLiabilities() {
	r.t.Helper()
	r.postLiability(r.vat, jp5ReturnFirst, 120000)
	r.postLiability(r.vat, jp5ReturnSecond, 120000)
	r.postLiability(r.vat, jp5ReturnThird, 120000)
	r.postLiability(r.vat, jp5ReturnFourth, 120000)
	r.postLiability(r.vat, jp5ReturnSplitVAT, 70000)
	r.postLiability(r.income, jp5ReturnSplitIncome, 30000)
	r.postLiability(r.vat, jp5ReturnPending, 120000)
	paymentFamilyDrain(r.t, r.a)
	vatLiabilities := jp5LiabilitiesByOrigin(r.t, r.a, r.vatAccount)
	incomeLiabilities := jp5LiabilitiesByOrigin(r.t, r.a, r.incomeAcct)
	for _, key := range []string{jp5ReturnFirst, jp5ReturnSecond, jp5ReturnThird, jp5ReturnFourth, jp5ReturnSplitVAT, jp5ReturnPending} {
		ref, ok := vatLiabilities[key]
		if !ok {
			r.t.Fatalf("VAT liability %s missing from account read", key)
		}
		r.liabilities[key] = ref
	}
	incomeRef, ok := incomeLiabilities[jp5ReturnSplitIncome]
	if !ok {
		r.t.Fatal("income liability missing from account read")
	}
	r.liabilities[jp5ReturnSplitIncome] = incomeRef
	for _, key := range []string{jp5ReturnFirst, jp5ReturnSecond, jp5ReturnThird, jp5ReturnFourth, jp5ReturnPending} {
		order := jp5OrderForLiability(r.t, r.a, r.vatAccount, r.liabilities[key])
		if order == "" {
			r.t.Fatalf("payment order for %s missing", key)
		}
		r.orders[key] = order
	}
	composed := jp5CreateComposedOrder(r.t, r.a, r.liabilities[jp5ReturnSplitVAT], r.liabilities[jp5ReturnSplitIncome])
	r.splitOrder = composed.Reference
	if composed.Kind != paymentsmodule.PaymentOrderKindComposed || composed.State != paymentsmodule.PaymentOrderStateIssued ||
		composed.Amount != jp5SplitAmount || len(composed.Lines) != 2 {
		r.t.Fatalf("composed split order = %+v", composed)
	}
}

func (r *jp5Run) postLiability(reg *a1sRegistration, returnType string, minor int64) {
	r.t.Helper()
	payload := reg.firstPosting(returnType, minor, jp5DueDay)
	payload["return_type"] = returnType
	a1sApplyHandoff(r.t, r.a, payload)
}

func (r *jp5Run) loadStatement(lines []paymentFileLine) accounting.BankStatement {
	r.t.Helper()
	r.books.sequence++
	statement := camt053Statement(r.a.pack, camt053Spec{
		SequenceNo: r.books.sequence, StatementOn: jp5StatementDay,
		OpeningMinor: r.books.balance, Lines: lines,
	})
	for _, line := range lines {
		r.books.balance += line.AmountMinor
	}
	return loadBankFile(r.t, r.a, cast.TreasuryOfficer.Token, r.a.pack.Accounting.BankAccounts[0].Code, statement)
}

func (r *jp5Run) clearPayment(orderRef, creditEntry string, amountMinor int64, accounts ...string) jp5Cleared {
	r.t.Helper()
	before := make(map[string]map[string]bool, len(accounts))
	for _, account := range accounts {
		before[account] = jp5ReceiptReferences(r.t, r.a, account)
	}
	r.loadStatement([]paymentFileLine{{
		Reference: creditEntry, ValueOn: jp5ValueDay, AmountMinor: amountMinor,
		Text: "Example receipt", CreditorReference: orderRef,
	}})
	paymentFamilyDrain(r.t, r.a)
	var receipts []accounting.ReceiptSummary
	for _, account := range accounts {
		receipts = append(receipts, jp5NewReceipts(r.t, r.a, account, before[account])...)
	}
	if len(receipts) != len(accounts) {
		r.t.Fatalf("new receipts = %+v from accounts %v, want %d", receipts, accounts, len(accounts))
	}
	paymentRef := jp5ParentPayment(receipts[0].PaymentReference)
	view := jp5ReadPayment(r.t, r.a, paymentRef)
	if view.State != paymentsmodule.PaymentStateCleared {
		r.t.Fatalf("cleared payment %s state = %s", paymentRef, view.State)
	}
	order := jp5ReadOrder(r.t, r.a, orderRef)
	if len(accounts) == 1 && order.State != paymentsmodule.PaymentOrderStatePaid {
		r.t.Fatalf("order %s after clearance = %s, want paid", orderRef, order.State)
	}
	return jp5Cleared{
		payment: view, receipts: receipts, creditEntry: creditEntry, order: orderRef,
	}
}

func (r *jp5Run) loadReturn(entryRef, originalEntry string, amountMinor int64) accounting.BankStatement {
	r.t.Helper()
	return r.loadStatement([]paymentFileLine{{
		Reference: entryRef, ValueOn: jp5ValueDay, AmountMinor: amountMinor,
		Text: "Returned payment", ReturnReasonCode: jp5ReturnReason,
		OriginalReference: originalEntry,
	}})
}

func (r *jp5Run) reverseOnce() jp5Cleared {
	r.t.Helper()
	first := r.clearPayment(r.orders[jp5ReturnFirst], jp5CreditFirst, 120000, r.vatAccount)
	statement := r.loadReturn(jp5ReturnLineFirst, first.creditEntry, -120000)
	lineRef := statement.Lines[0].LineReference
	r.a.dispatchPass(r.t)
	if got := jp5BankLineOutcome(r.t, r.a, lineRef); got != "return" {
		r.t.Fatalf("return line outcome = %q, want return", got)
	}
	reported := jp5ReadPayment(r.t, r.a, first.payment.Reference)
	if reported.State != paymentsmodule.PaymentStateReturnReported {
		r.t.Fatalf("reported payment state = %s, want return_reported", reported.State)
	}
	partRef := reported.Parts[0].Reference
	jp5AssertProblemEvent(r.t, r.a, partRef, 2, lineRef)
	paymentFamilyDrain(r.t, r.a)
	reversed := jp5ReadPayment(r.t, r.a, first.payment.Reference)
	if reversed.State != paymentsmodule.PaymentStateReversed || reversed.Parts[0].Reference != partRef {
		r.t.Fatalf("reversed payment = %+v", reversed)
	}
	order := jp5ReadOrder(r.t, r.a, first.order)
	if order.State != paymentsmodule.PaymentOrderStateIssued || order.Amount != jp5FullAmount {
		r.t.Fatalf("reopened order = %+v, want issued for %s", order, jp5FullAmount)
	}
	if got := jp5OutboxCount(r.t, r.a, paymentsmodule.PaymentReturnNotifiedType, first.payment.Reference); got != 1 {
		r.t.Fatalf("return notices = %d, want 1", got)
	}
	if got := jp5OwnerNoticeCount(r.t, r.a, first.payment.Reference); got != 1 {
		r.t.Fatalf("owner return notices = %d, want 1", got)
	}
	problem := jp5ProblemForReceipt(r.t, r.a, first.receipts[0].ReceiptReference)
	if problem.State != jp5ProblemStateReversed || problem.DecidedBy != accountingcontract.Source {
		r.t.Fatalf("auto-verified ledger problem = %+v", problem)
	}
	first.returnLine = lineRef
	first.problem = problem
	return first
}

func (r *jp5Run) mismatchedReturnWaitsForOfficer() jp5Cleared {
	r.t.Helper()
	second := r.clearPayment(r.orders[jp5ReturnSecond], jp5CreditSecond, 120000, r.vatAccount)
	r.loadReturn(jp5ReturnLineSecond, second.creditEntry, -110000)
	paymentFamilyDrain(r.t, r.a)
	reported := jp5ReadPayment(r.t, r.a, second.payment.Reference)
	if reported.State != paymentsmodule.PaymentStateReturnReported {
		r.t.Fatalf("mismatched payment state = %s, want return_reported", reported.State)
	}
	problem := jp5ProblemForReceipt(r.t, r.a, second.receipts[0].ReceiptReference)
	if problem.State != jp5ProblemStateReported || problem.Revision != 1 {
		r.t.Fatalf("mismatched ledger problem = %+v, want reported revision 1", problem)
	}
	if got := jp5ReceiptState(r.t, r.a, second.receipts[0].ReceiptReference); got != jp5ReceiptApplied {
		r.t.Fatalf("receipt before verification = %s, want applied", got)
	}
	if got := jp5ReversalCount(r.t, r.a, second.receipts[0].ReceiptReference); got != 0 {
		r.t.Fatalf("reversals before verification = %d, want 0", got)
	}
	verified := jp5VerifyProblem(r.t, r.a, problem.ProblemReference, 1)
	if verified.State != jp5ProblemStateReversed || verified.DecidedBy != "principal-accounting-a" {
		r.t.Fatalf("officer verified problem = %+v", verified)
	}
	paymentFamilyDrain(r.t, r.a)
	if got := jp5ReceiptState(r.t, r.a, second.receipts[0].ReceiptReference); got != jp5ProblemStateReversed {
		r.t.Fatalf("receipt after verification = %s, want reversed", got)
	}
	if got := jp5ReadPayment(r.t, r.a, second.payment.Reference).State; got != paymentsmodule.PaymentStateReversed {
		r.t.Fatalf("payment after verification = %s, want reversed", got)
	}
	return second
}

func (r *jp5Run) splitReturnReversesWhenBothArrive() jp5Cleared {
	r.t.Helper()
	split := r.clearPayment(r.splitOrder, jp5CreditSplit, 100000, r.vatAccount, r.incomeAcct)
	if len(split.payment.Parts) != 2 {
		r.t.Fatalf("split payment parts = %+v", split.payment.Parts)
	}
	firstPart, secondPart := split.payment.Parts[0], split.payment.Parts[1]
	if firstPart.Amount != jp5VATPartAmount || secondPart.Amount != jp5IncomePartAmount ||
		firstPart.AccountReference != r.vatAccount || secondPart.AccountReference != r.incomeAcct {
		r.t.Fatalf("split parts = %+v", split.payment.Parts)
	}
	statement := r.loadReturn(jp5ReturnLineSplit, split.creditEntry, -100000)
	lineRef := statement.Lines[0].LineReference
	r.a.dispatchPass(r.t)
	reported := jp5ReadPayment(r.t, r.a, split.payment.Reference)
	if reported.State != paymentsmodule.PaymentStateReturnReported {
		r.t.Fatalf("split payment state after return = %s, want return_reported", reported.State)
	}
	jp5AssertProblemEvent(r.t, r.a, firstPart.Reference, 2, lineRef)
	jp5AssertProblemEvent(r.t, r.a, secondPart.Reference, 2, lineRef)
	r.a.dispatchPass(r.t)
	heldEvent := jp5ReversedEventPrefix + secondPart.Reference
	jp5HoldAccountingDelivery(r.t, r.a, heldEvent, jp5AccountingDeliveryDest)
	paymentFamilyDrain(r.t, r.a)
	if got := jp5ReadPayment(r.t, r.a, split.payment.Reference).State; got != paymentsmodule.PaymentStateReturnReported {
		r.t.Fatalf("split payment after one reversal = %s, want return_reported", got)
	}
	jp5ReleaseAccountingDelivery(r.t, r.a, heldEvent, jp5AccountingDeliveryDest)
	paymentFamilyDrain(r.t, r.a)
	final := jp5ReadPayment(r.t, r.a, split.payment.Reference)
	if final.State != paymentsmodule.PaymentStateReversed {
		r.t.Fatalf("split payment after both reversals = %s, want reversed", final.State)
	}
	for _, receipt := range split.receipts {
		problem := jp5ProblemForReceipt(r.t, r.a, receipt.ReceiptReference)
		if problem.State != jp5ProblemStateReversed {
			r.t.Fatalf("split ledger problem %s = %s, want reversed", problem.ProblemReference, problem.State)
		}
	}
	return split
}

func (r *jp5Run) verifyFirstReceipt(first jp5Cleared) {
	r.t.Helper()
	view := jp5ReadReceiptView(r.t, r.a, first.payment.Reference)
	if view.Number == "" || view.State != paymentsmodule.PaymentStateReversed || view.ReversedOn != jp5ValueDay {
		r.t.Fatalf("reversed receipt view = %+v", view)
	}
	verify := journeyCall(r.t, r.a, "verify reversed receipt", http.MethodGet,
		"/api/v1/payment-receipts/"+view.Number+"/verification", "", "")
	checked := journeyDecodeResponse[paymentsmodule.PaymentReceiptVerification](r.t, "verify reversed receipt", verify, http.StatusOK)
	if !checked.Valid || !checked.SignatureValid || checked.Status != paymentsmodule.PaymentStateReversed ||
		checked.State != paymentsmodule.PaymentStateReversed || checked.ReversedOn != jp5ValueDay ||
		checked.Number != view.Number || checked.Amount != jp5FullAmount {
		r.t.Fatalf("receipt verification = %+v", checked)
	}
}

func (r *jp5Run) closeWithoutReversal() jp5Cleared {
	r.t.Helper()
	third := r.clearPayment(r.orders[jp5ReturnThird], jp5CreditThird, 120000, r.vatAccount)
	r.loadReturn(jp5ReturnLineThird, third.creditEntry, -115000)
	paymentFamilyDrain(r.t, r.a)
	problem := jp5ProblemForReceipt(r.t, r.a, third.receipts[0].ReceiptReference)
	if problem.State != jp5ProblemStateReported || problem.Revision != 1 {
		r.t.Fatalf("third ledger problem = %+v, want reported revision 1", problem)
	}
	closed := jp5CloseProblem(r.t, r.a, problem.ProblemReference, 1)
	if closed.State != jp5ProblemStateClosed || closed.Revision != 2 {
		r.t.Fatalf("closed ledger problem = %+v", closed)
	}
	paymentFamilyDrain(r.t, r.a)
	payment := jp5ReadPayment(r.t, r.a, third.payment.Reference)
	if payment.State != paymentsmodule.PaymentStateCleared {
		r.t.Fatalf("payment after no-reversal closure = %s, want cleared", payment.State)
	}
	order := jp5ReadOrder(r.t, r.a, third.order)
	if order.State != paymentsmodule.PaymentOrderStatePaid {
		r.t.Fatalf("order after no-reversal closure = %s, want paid", order.State)
	}
	if got := jp5ReceiptState(r.t, r.a, third.receipts[0].ReceiptReference); got != jp5ReceiptApplied {
		r.t.Fatalf("receipt after no-reversal closure = %s, want applied", got)
	}
	partRef := payment.Parts[0].Reference
	if got := jp5AccountingOutboxCount(r.t, r.a, accountingcontract.EventType(accountingcontract.ActionPaymentProblemClosed), partRef); got != 1 {
		r.t.Fatalf("closed problem events = %d, want 1", got)
	}
	if got := jp5AccountingOutboxField(r.t, r.a, accountingcontract.EventType(accountingcontract.ActionPaymentProblemClosed), partRef,
		"outcome"); got != "no_reversal" {
		r.t.Fatalf("closed problem outcome = %q, want no_reversal", got)
	}
	third.problem = problem
	return third
}

func (r *jp5Run) manualReportReversedByOfficer() jp5Cleared {
	r.t.Helper()
	fourth := r.clearPayment(r.orders[jp5ReturnFourth], jp5CreditFourth, 120000, r.vatAccount)
	reported := jp5ReportProblem(r.t, r.a, fourth.payment.Reference,
		paymentsmodule.PaymentProblemClassDishonoured, paymentsmodule.PaymentProblemSourceTaxpayer)
	if reported.State != paymentsmodule.PaymentStateReturnReported {
		r.t.Fatalf("manual report state = %s, want return_reported", reported.State)
	}
	paymentFamilyDrain(r.t, r.a)
	problem := jp5ProblemForReceipt(r.t, r.a, fourth.receipts[0].ReceiptReference)
	if problem.State != jp5ProblemStateReported || problem.Revision != 1 {
		r.t.Fatalf("manual ledger problem = %+v, want reported revision 1", problem)
	}
	if got := jp5ReadPayment(r.t, r.a, fourth.payment.Reference).State; got != paymentsmodule.PaymentStateReturnReported {
		r.t.Fatalf("payment after manual report = %s, want return_reported", got)
	}
	attempt := journeyStepRequest(r.t, r.a, "payments officer verifies in ledger", http.MethodPost,
		jp5ProblemPath+problem.ProblemReference+jp5ProblemVerification, cast.PaymentsOfficer.Token,
		map[string]any{"revision": 1, "decision": "verify"})
	refusal := journeyProblemResponse(r.t, "payments officer verifies in ledger", attempt, http.StatusForbidden)
	if !jp5HasReason(refusal, "role_missing") {
		r.t.Fatalf("payments officer ledger refusal = %+v, want role_missing", refusal.Errors)
	}
	verified := jp5VerifyProblem(r.t, r.a, problem.ProblemReference, 1)
	if verified.State != jp5ProblemStateReversed {
		r.t.Fatalf("manual ledger problem after verification = %+v", verified)
	}
	paymentFamilyDrain(r.t, r.a)
	if got := jp5ReadPayment(r.t, r.a, fourth.payment.Reference).State; got != paymentsmodule.PaymentStateReversed {
		r.t.Fatalf("payment after manual verification = %s, want reversed", got)
	}
	if got := jp5ReceiptState(r.t, r.a, fourth.receipts[0].ReceiptReference); got != jp5ProblemStateReversed {
		r.t.Fatalf("manual receipt after verification = %s, want reversed", got)
	}
	return fourth
}

func (r *jp5Run) assertRefusals() {
	r.t.Helper()
	received := r.receivedFromNotification()
	validBody := map[string]any{
		"class":        paymentsmodule.PaymentProblemClassDishonoured,
		"source_party": paymentsmodule.PaymentProblemSourceTaxpayer,
	}
	conflict := journeyStepRequest(r.t, r.a, "report received payment", http.MethodPost,
		"/api/v1/payments/"+received+"/problem-reports", cast.PaymentsOfficer.Token, validBody)
	journeyConflict(r.t, "report received payment", conflict, "/state", "payment_not_cleared")
	missing := map[string]any{"class": paymentsmodule.PaymentProblemClassDishonoured}
	invalid := journeyStepRequest(r.t, r.a, "report without source party", http.MethodPost,
		"/api/v1/payments/"+received+"/problem-reports", cast.PaymentsOfficer.Token, missing)
	journeyAssertIssue(r.t, "report without source party", invalid,
		"/source_party", "source_party_required", "")
}

func (r *jp5Run) receivedFromNotification() string {
	r.t.Helper()
	notification := camt054Notification(r.a.pack, camt054Spec{Lines: []paymentFileLine{{
		Reference: jp5NotificationPending, ValueOn: jp5ValueDay, AmountMinor: 120000,
		Text: "Pending receipt", CreditorReference: r.orders[jp5ReturnPending],
	}}})
	loaded := loadBankFile(r.t, r.a, cast.TreasuryOfficer.Token, r.a.pack.Accounting.BankAccounts[0].Code, notification)
	assertLoadedBankFile(r.t, r.a, loaded, "notification", 1)
	paymentFamilyDrain(r.t, r.a)
	received := readJSONString(r.t, r.a.services.PaymentsStore,
		`SELECT COALESCE((SELECT reference FROM payments.payment
		 WHERE payment_reference=$1 AND state=$2 ORDER BY created_at DESC LIMIT 1),'')`,
		r.orders[jp5ReturnPending], paymentsmodule.PaymentStateReceived)
	if received == "" {
		r.t.Fatal("notification created no received payment")
	}
	return received
}

func (r *jp5Run) assertReplays(first, third jp5Cleared) {
	r.t.Helper()
	partRef := first.payment.Parts[0].Reference
	reportsBefore := jp5ProblemReportCount(r.t, r.a, first.payment.Reference)
	line := r.loadReturn(jp5ReturnLineFirstAgain, first.creditEntry, -120000)
	paymentFamilyDrain(r.t, r.a)
	if got := jp5BankLineOutcome(r.t, r.a, line.Lines[0].LineReference); got != "return" {
		r.t.Fatalf("repeated return line outcome = %q, want return", got)
	}
	if got := jp5ProblemReportCount(r.t, r.a, first.payment.Reference); got != reportsBefore || got != 1 {
		r.t.Fatalf("reports after repeated return line = %d, want %d", got, reportsBefore)
	}
	if got := jp5OutboxCount(r.t, r.a, paymentcontract.TypePrefix+paymentcontract.ActionPaymentProblemReported, partRef); got != 1 {
		r.t.Fatalf("problem report events after repeat = %d, want 1", got)
	}
	noticesBefore := jp5OutboxCount(r.t, r.a, paymentsmodule.PaymentReturnNotifiedType, first.payment.Reference)
	reversedEvent := jp5ReversedEventPrefix + partRef
	jp5RedeliverAccounting(r.t, r.a, reversedEvent, jp5AccountingDeliveryDest)
	if got := jp5OutboxCount(r.t, r.a, paymentsmodule.PaymentReturnNotifiedType, first.payment.Reference); got != noticesBefore || got != 1 {
		r.t.Fatalf("return notices after payment_reversed replay = %d, want %d", got, noticesBefore)
	}
	if got := jp5ReversalCount(r.t, r.a, first.receipts[0].ReceiptReference); got != 1 {
		r.t.Fatalf("reversals after payment_reversed replay = %d, want 1", got)
	}
	thirdPart := third.payment.Parts[0].Reference
	revisionBefore := jp5ReadPayment(r.t, r.a, third.payment.Reference).Revision
	closedEvent := jp5ClosedEventPrefix + third.problem.ProblemReference
	jp5RedeliverAccounting(r.t, r.a, closedEvent, jp5AccountingDeliveryDest)
	after := jp5ReadPayment(r.t, r.a, third.payment.Reference)
	if after.State != paymentsmodule.PaymentStateCleared || after.Revision != revisionBefore {
		r.t.Fatalf("payment after payment_problem_closed replay = %+v, want unchanged cleared", after)
	}
	if got := jp5ProblemReportHistoryCount(r.t, r.a, thirdPart, "payment_problem_closed"); got != 1 {
		r.t.Fatalf("closure history rows after replay = %d, want 1", got)
	}
}

func (r *jp5Run) assertLedger(first, second, split jp5Cleared) {
	r.t.Helper()
	r.assertFirstReceiptOnce(first)
	r.assertReopenedLiability()
	r.assertPenaltyJournal(first)
	r.assertEvidenceHistory(first)
	r.assertOtherReceiptsReversed(second, split)
}

func (r *jp5Run) assertFirstReceiptOnce(first jp5Cleared) {
	r.t.Helper()
	receipt := jp5ReceiptDetail(r.t, r.a, first.receipts[0].ReceiptReference)
	if receipt.State != jp5ProblemStateReversed || receipt.Revision != 2 || len(receipt.Allocations) == 0 {
		r.t.Fatalf("first ledger receipt = %+v, want reversed once", receipt)
	}
	if got := jp5ReversalCount(r.t, r.a, first.receipts[0].ReceiptReference); got != 1 {
		r.t.Fatalf("payment reversal entries = %d, want 1", got)
	}
}

func (r *jp5Run) assertReopenedLiability() {
	r.t.Helper()
	liability := jp5ReadLiability(r.t, r.a, r.liabilities[jp5ReturnFirst])
	if liability.Settlement != "open" || liability.Open != jp5FullAmount {
		r.t.Fatalf("reopened liability = %+v, want open %s", liability, jp5FullAmount)
	}
}

func (r *jp5Run) assertPenaltyJournal(first jp5Cleared) {
	r.t.Helper()
	partRef := first.payment.Parts[0].Reference
	eventType := accountingcontract.EventType(paymentsmodule.PaymentReversedAction)
	journalRef := jp5AccountingOutboxField(r.t, r.a, eventType, partRef, "journal_reference")
	if journalRef == "" {
		r.t.Fatal("payment_reversed event has no journal reference")
	}
	if got := jp5AccountingOutboxField(r.t, r.a, eventType, partRef, "penalty_amount"); got != jp5PenaltyAmount {
		r.t.Fatalf("payment_reversed penalty = %q, want %s", got, jp5PenaltyAmount)
	}
	if got := jp5AccountingOutboxCount(r.t, r.a, eventType, partRef); got != 1 {
		r.t.Fatalf("payment_reversed events = %d, want 1", got)
	}
	journal := jp5ReadJournal(r.t, r.a, journalRef)
	if got := jp5JournalPenaltyEntries(journal, first.receipts[0].ReceiptReference); got != 1 {
		r.t.Fatalf("dishonour penalty entries in %s = %d, want 1", journalRef, got)
	}
}

func (r *jp5Run) assertEvidenceHistory(first jp5Cleared) {
	r.t.Helper()
	history, err := audit.ReadHistory(r.t.Context(), r.a.accountingStore, first.problem.ProblemReference)
	if err != nil {
		r.t.Fatalf("read problem history: %v", err)
	}
	if len(history) != 3 {
		r.t.Fatalf("problem history rows = %d, want 3: %+v", len(history), history)
	}
	for _, entry := range history {
		if entry.BasisReference != first.returnLine ||
			entry.Metadata["statement_line_reference"] != first.returnLine {
			r.t.Fatalf("history row does not name statement line %s as evidence: %+v",
				first.returnLine, entry)
		}
	}
}

func (r *jp5Run) assertOtherReceiptsReversed(second, split jp5Cleared) {
	r.t.Helper()
	if got := jp5ReceiptState(r.t, r.a, second.receipts[0].ReceiptReference); got != jp5ProblemStateReversed {
		r.t.Fatalf("second receipt state = %s, want reversed", got)
	}
	for _, item := range split.receipts {
		if got := jp5ReceiptState(r.t, r.a, item.ReceiptReference); got != jp5ProblemStateReversed {
			r.t.Fatalf("split receipt %s state = %s, want reversed", item.ReceiptReference, got)
		}
	}
}

func jp5LiabilitiesByOrigin(t *testing.T, a *app, account string) map[string]string {
	t.Helper()
	resp := journeyCall(t, a, "account liabilities", http.MethodGet,
		"/api/v1/taxpayer-accounts/"+account+"/liabilities", cast.LedgerMaker.Token, "")
	items := journeyDecodeResponse[[]jp5Liability](t, "account liabilities", resp, http.StatusOK)
	out := make(map[string]string, len(items))
	for _, item := range items {
		out[item.OriginReference] = item.LiabilityReference
	}
	return out
}

func jp5OrderForLiability(t *testing.T, a *app, account, liability string) string {
	t.Helper()
	resp := journeyCall(t, a, "account payment orders", http.MethodGet,
		"/api/v1/taxpayer-accounts/"+account+"/payment-orders", cast.PaymentsOfficer.Token, "")
	orders := journeyDecodeResponse[[]paymentsmodule.PaymentOrder](t, "account payment orders", resp, http.StatusOK)
	for _, order := range orders {
		if order.LiabilityReference == liability && order.State == paymentsmodule.PaymentOrderStateIssued {
			return order.Reference
		}
	}
	return ""
}

func jp5CreateComposedOrder(t *testing.T, a *app, vatLiability, incomeLiability string) paymentsmodule.PaymentOrder {
	t.Helper()
	body := map[string]any{
		"kind": paymentsmodule.PaymentOrderKindComposed,
		"lines": []any{
			map[string]any{"liability_reference": vatLiability, "amount": jp5VATPartAmount},
			map[string]any{"liability_reference": incomeLiability, "amount": jp5IncomePartAmount},
		},
	}
	resp := journeyStepRequest(t, a, "create composed order", http.MethodPost,
		paymentsmodule.PaymentOrdersPath, cast.PaymentsOfficer.Token, body)
	return journeyDecodeResponse[paymentsmodule.PaymentOrder](t, "create composed order",
		resp, http.StatusCreated)
}

func jp5ReceiptReferences(t *testing.T, a *app, account string) map[string]bool {
	t.Helper()
	seen := map[string]bool{}
	for _, item := range jp5AccountReceipts(t, a, account) {
		seen[item.ReceiptReference] = true
	}
	return seen
}

func jp5AccountReceipts(t *testing.T, a *app, account string) []accounting.ReceiptSummary {
	t.Helper()
	resp := journeyCall(t, a, "account receipts", http.MethodGet,
		"/api/v1/taxpayer-accounts/"+account+"/receipts", cast.LedgerMaker.Token, "")
	return journeyDecodeResponse[[]accounting.ReceiptSummary](t, "account receipts", resp, http.StatusOK)
}

func jp5NewReceipts(t *testing.T, a *app, account string, before map[string]bool) []accounting.ReceiptSummary {
	t.Helper()
	out := make([]accounting.ReceiptSummary, 0, 1)
	for _, item := range jp5AccountReceipts(t, a, account) {
		if !before[item.ReceiptReference] {
			out = append(out, item)
		}
	}
	return out
}

func jp5ParentPayment(partReference string) string {
	if index := strings.LastIndex(partReference, "-"); index > 0 {
		return partReference[:index]
	}
	return partReference
}

func jp5ReadPayment(t *testing.T, a *app, reference string) paymentsmodule.Payment {
	t.Helper()
	resp := journeyCall(t, a, "read payment", http.MethodGet,
		"/api/v1/payments/"+reference, cast.PaymentsOfficer.Token, "")
	return journeyDecodeResponse[paymentsmodule.Payment](t, "read payment", resp, http.StatusOK)
}

func jp5ReadOrder(t *testing.T, a *app, reference string) paymentsmodule.PaymentOrder {
	t.Helper()
	resp := journeyCall(t, a, "read payment order", http.MethodGet,
		"/api/v1/payment-orders/"+reference, cast.PaymentsOfficer.Token, "")
	return journeyDecodeResponse[paymentsmodule.PaymentOrder](t, "read payment order", resp, http.StatusOK)
}

func jp5ReportProblem(t *testing.T, a *app, payment, class, source string) paymentsmodule.Payment {
	t.Helper()
	body := map[string]any{"class": class, "source_party": source}
	resp := journeyStepRequest(t, a, "report payment problem", http.MethodPost,
		"/api/v1/payments/"+payment+"/problem-reports", cast.PaymentsOfficer.Token, body)
	return journeyDecodeResponse[paymentsmodule.Payment](t, "report payment problem", resp, http.StatusOK)
}

func jp5ReadProblem(t *testing.T, a *app, reference string) jp5Problem {
	t.Helper()
	resp := journeyCall(t, a, "read ledger problem", http.MethodGet,
		jp5ProblemPath+reference, cast.LedgerMaker.Token, "")
	return journeyDecodeResponse[jp5Problem](t, "read ledger problem", resp, http.StatusOK)
}

func jp5ProblemForReceipt(t *testing.T, a *app, receipt string) jp5Problem {
	t.Helper()
	items, err := (accounting.WorkInFlightQuery{Store: a.accountingStore, Pack: a.pack}).
		WorkInFlight(t.Context(), paymentcontract.Source)
	if err != nil {
		t.Fatalf("read ledger work in flight: %v", err)
	}
	for _, item := range items {
		if item.Kind != accounting.WorkKindProblem {
			continue
		}
		problem := jp5ReadProblem(t, a, item.Reference)
		if problem.Receipt == receipt {
			return problem
		}
	}
	t.Fatalf("no open ledger problem for receipt %s", receipt)
	return jp5Problem{}
}

func jp5VerifyProblem(t *testing.T, a *app, reference string, revision int) jp5Problem {
	t.Helper()
	resp := journeyStepRequest(t, a, "verify ledger problem", http.MethodPost,
		jp5ProblemPath+reference+jp5ProblemVerification, cast.LedgerMaker.Token,
		map[string]any{"revision": revision, "decision": "verify"})
	return journeyDecodeResponse[jp5Problem](t, "verify ledger problem", resp, http.StatusOK)
}

func jp5CloseProblem(t *testing.T, a *app, reference string, revision int) jp5Problem {
	t.Helper()
	resp := journeyStepRequest(t, a, "close ledger problem", http.MethodPost,
		jp5ProblemPath+reference+jp5ProblemVerification, cast.LedgerMaker.Token,
		map[string]any{"revision": revision, "decision": "close", "reason": jp5ReasonClose})
	return journeyDecodeResponse[jp5Problem](t, "close ledger problem", resp, http.StatusOK)
}

func jp5ReceiptState(t *testing.T, a *app, receipt string) string {
	t.Helper()
	return jp5ReceiptDetail(t, a, receipt).State
}

func jp5ReceiptDetail(t *testing.T, a *app, receipt string) accounting.ReceiptDetail {
	t.Helper()
	resp := journeyCall(t, a, "read ledger receipt", http.MethodGet,
		"/api/v1/receipts/"+receipt, cast.LedgerMaker.Token, "")
	return journeyDecodeResponse[accounting.ReceiptDetail](t, "read ledger receipt", resp, http.StatusOK)
}

func jp5ReadLiability(t *testing.T, a *app, reference string) jp5Liability {
	t.Helper()
	resp := journeyCall(t, a, "read ledger liability", http.MethodGet,
		"/api/v1/liabilities/"+reference, cast.LedgerMaker.Token, "")
	return journeyDecodeResponse[jp5Liability](t, "read ledger liability", resp, http.StatusOK)
}

func jp5ReadJournal(t *testing.T, a *app, reference string) jp5Journal {
	t.Helper()
	resp := journeyCall(t, a, "read ledger journal", http.MethodGet,
		"/api/v1/journals/"+reference, cast.LedgerMaker.Token, "")
	return journeyDecodeResponse[jp5Journal](t, "read ledger journal", resp, http.StatusOK)
}

func jp5JournalPenaltyEntries(journal jp5Journal, receipt string) int {
	count := 0
	for _, entry := range journal.Entries {
		if entry.Kind == "dishonour_penalty" && entry.BusinessReference == receipt {
			count++
		}
	}
	return count
}

func jp5ReadReceiptView(t *testing.T, a *app, identifier string) paymentsmodule.PaymentReceiptView {
	t.Helper()
	resp := journeyCall(t, a, "read payment receipt", http.MethodGet,
		"/api/v1/payment-receipts/"+identifier, cast.PaymentsOfficer.Token, "")
	return journeyDecodeResponse[paymentsmodule.PaymentReceiptView](t, "read payment receipt", resp, http.StatusOK)
}

func jp5BankLineOutcome(t *testing.T, a *app, line string) string {
	t.Helper()
	return readJSONString(t, a.services.PaymentsStore,
		`SELECT COALESCE((SELECT outcome FROM payments.bank_line
		 WHERE bank_account=$2 AND ledger_line_id=$1::bigint),'')`, line, bankFileAccount)
}

func jp5AssertProblemEvent(t *testing.T, a *app, part string, version int, line string) {
	t.Helper()
	eventType := paymentcontract.TypePrefix + paymentcontract.ActionPaymentProblemReported
	got := readJSONString(t, a.services.PaymentsStore,
		`SELECT (data->>'schema_version')::int || ':' || COALESCE(data->>'statement_line_reference','')
		 FROM payments.outbox WHERE event_type=$1 AND subject=$2 ORDER BY id DESC LIMIT 1`,
		eventType, part)
	want := fmt.Sprintf("%d:%s", version, line)
	if got != want {
		t.Fatalf("problem event for %s = %q, want %q", part, got, want)
	}
}

func jp5OutboxCount(t *testing.T, a *app, eventType, subject string) int64 {
	t.Helper()
	return readJSONCount(t, a.services.PaymentsStore,
		`SELECT count(*) FROM payments.outbox WHERE event_type=$1 AND subject=$2`, eventType, subject)
}

func jp5AccountingOutboxCount(t *testing.T, a *app, eventType, subject string) int64 {
	t.Helper()
	return readJSONCount(t, a.accountingStore,
		`SELECT count(*) FROM accounting.outbox WHERE event_type=$1 AND subject=$2`, eventType, subject)
}

func jp5AccountingOutboxField(t *testing.T, a *app, eventType, subject, field string) string {
	t.Helper()
	return readJSONString(t, a.accountingStore,
		`SELECT COALESCE(data->>$3,'') FROM accounting.outbox
		 WHERE event_type=$1 AND subject=$2 ORDER BY id DESC LIMIT 1`, eventType, subject, field)
}

func jp5OwnerNoticeCount(t *testing.T, a *app, payment string) int64 {
	t.Helper()
	return readJSONCount(t, a.store,
		`SELECT count(*) FROM owner_notice WHERE event_id=$1 AND family=$2`,
		jp5NotifiedEventPrefix+payment, countrypack.NoticePaymentReturnNotified)
}

func jp5ProblemReportCount(t *testing.T, a *app, payment string) int64 {
	t.Helper()
	return readJSONCount(t, a.services.PaymentsStore,
		`SELECT count(*) FROM payments.payment_problem_report WHERE payment_reference=$1`, payment)
}

func jp5ProblemReportHistoryCount(t *testing.T, a *app, part, action string) int64 {
	t.Helper()
	return readJSONCount(t, a.services.PaymentsStore,
		`SELECT count(*) FROM history_record WHERE target=$1 AND action=$2`, part, action)
}

func jp5ReversalCount(t *testing.T, a *app, receipt string) int64 {
	t.Helper()
	return readJSONCount(t, a.accountingStore,
		`SELECT count(*) FROM accounting.ledger_entry e
		 JOIN accounting.ledger_entry original ON original.id=e.reverses_entry_id
		 JOIN accounting.receipt r ON r.entry_id=original.id
		 WHERE r.receipt_reference=$1 AND e.kind='payment_reversal'`, receipt)
}

func jp5RedeliverAccounting(t *testing.T, a *app, eventID, destination string) {
	t.Helper()
	now := a.clock.Now().UTC()
	tag, err := a.accountingStore.Exec(t.Context(), `UPDATE accounting.event_delivery
		SET state='pending', next_attempt_at=$3, acknowledged_at=NULL,
		    lease_owner='', lease_token='', lease_expires_at=NULL,
		    last_error='', updated_at=$3
		WHERE destination=$1 AND event_id=$2 AND state='acknowledged'`,
		destination, eventID, now)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("reset accounting delivery %s/%s: rows=%d err=%v", destination, eventID, tag.RowsAffected(), err)
	}
	paymentFamilyDrain(t, a)
}

func jp5HoldAccountingDelivery(t *testing.T, a *app, eventID, destination string) {
	t.Helper()
	var outboxID int64
	var subject string
	var revision, sequence int
	err := a.accountingStore.QueryRow(t.Context(), `SELECT id, subject, revision, sequence
		FROM accounting.outbox WHERE event_id=$1`, eventID).Scan(&outboxID, &subject, &revision, &sequence)
	if err != nil {
		t.Fatalf("read accounting outbox %s: %v", eventID, err)
	}
	now := a.clock.Now().UTC()
	_, err = a.accountingStore.Exec(t.Context(), `INSERT INTO accounting.event_delivery
		(destination, event_id, subject, revision, sequence, outbox_id,
		 state, next_attempt_at, created_at, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,'pending',$7,$8,$8)`,
		destination, eventID, subject, revision, sequence, outboxID, now.Add(time.Hour), now)
	if err != nil {
		t.Fatalf("hold accounting delivery %s: %v", eventID, err)
	}
}

func jp5ReleaseAccountingDelivery(t *testing.T, a *app, eventID, destination string) {
	t.Helper()
	now := a.clock.Now().UTC()
	tag, err := a.accountingStore.Exec(t.Context(), `UPDATE accounting.event_delivery
		SET next_attempt_at=$3, updated_at=$3
		WHERE destination=$1 AND event_id=$2 AND state='pending'`, destination, eventID, now)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("release accounting delivery %s: rows=%d err=%v", eventID, tag.RowsAffected(), err)
	}
}

func jp5HasReason(problem api.Problem, reason string) bool {
	for _, issue := range problem.Errors {
		if issue.Reason == reason {
			return true
		}
	}
	return false
}
