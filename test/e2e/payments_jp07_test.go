package e2e

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
)

const (
	jp07Label             = "paymentsjp07"
	jp07FirstReturnDay    = "2027-01-05"
	jp07SecondReturnDay   = "2027-02-05"
	jp07ThirdReturnDay    = "2027-03-05"
	jp07FourthReturnDay   = "2027-04-05"
	jp07FirstValueDay     = "2027-02-04"
	jp07ThirdValueDay     = "2027-03-04"
	jp07FourthValueDay    = "2027-04-04"
	jp07SecondStatementOn = "2027-02-05"
	jp07ThirdStatementOn  = "2027-03-05"
	jp07FourthStatementOn = "2027-04-05"

	jp07Amount500  = "500.00"
	jp07Amount250  = "250.00"
	jp07Amount1000 = "1000.00"
	jp07Amount900  = "900.00"
	jp07Reason     = "recalled by the bank the same day"

	jp07Minor500        int64 = 50000
	jp07Minor250        int64 = 25000
	jp07Minor1000       int64 = 100000
	jp07PartSuffix            = "-1"
	jp07StepSaveDraft         = "save return draft"
	jp07StepCancelFirst       = "cancel received payment"
	jp07StepCancelClear       = "cancel cleared payment"

	jp07CancelAction     = "payment_cancelled"
	jp07ReasonRequired   = "reason_required"
	jp07AlreadyCleared   = "payment_already_cleared"
	jp07StatementPointer = "/file"
	jp07AlreadyLoaded    = "statement_already_loaded"
	jp07StatePointer     = "/state"
	jp07ReasonPointer    = "/reason"
	jp07TimelineTarget   = "payment"

	jp07EntryOne   = "JP07-INT-1"
	jp07EntryTwo   = "JP07-INT-2"
	jp07EntryThree = "JP07-STM-3"
	jp07EntryFour  = "JP07-NTF-4"

	jp07OutboxTotalSQL       = `SELECT count(*) FROM payments.outbox`
	jp07PaymentTotalSQL      = `SELECT count(*) FROM payments.payment`
	jp07OrderPaymentCountSQL = `SELECT count(*) FROM payments.payment
		WHERE payment_reference = $1`
	jp07OrderPaymentRefSQL = `SELECT reference FROM payments.payment
		WHERE payment_reference = $1 ORDER BY reference LIMIT 1`
	jp07LatestBankLineSQL = `SELECT outcome || ':' || COALESCE(reason, '') || ':' ||
		amount_minor::text FROM payments.bank_line
		WHERE bank_account = $1 AND entry_reference = $2
		ORDER BY ledger_line_id DESC LIMIT 1`
)

type jp07Journey struct {
	a            *app
	fx           approvedTaxpayer
	account      string
	vatAccount   string
	incomeAcct   string
	first        string
	second       string
	third        string
	fourth       string
	paymentOne   string
	paymentTwo   string
	paymentThree string
	paymentFour  string
	intraday     []byte
	seenOrders   map[string]bool
}

func TestJP07CancelPaymentBeforeClear(t *testing.T) {
	t.Parallel()
	a := startPaymentsApp(t, jp07Label, acceptCamtCollections)
	j := &jp07Journey{a: a, seenOrders: map[string]bool{}}
	j.setupTaxpayer(t)
	j.account = j.collectionAccount(t)
	j.first = j.fileOrder(t, jp07FirstReturnDay, jp07Minor500, jp07Amount500, "jp07-return-1")
	j.second = j.fileOrder(t, jp07SecondReturnDay, jp07Minor500, jp07Amount500, "jp07-return-2")

	j.stepIntradayBeforeClear(t)
	j.stepCancelBeforeClear(t)
	j.stepStatementClearsSecond(t)
	j.stepStatementThenNotification(t)
	j.stepNotificationThenShortStatement(t)
	j.stepReplaysAndRefusals(t)
	j.assertLedgerAndOrders(t)
}

func (j *jp07Journey) setupTaxpayer(t *testing.T) {
	t.Helper()
	j.fx = registerTaxpayerWithVAT(t, j.a, registrationSetup{
		Kind: "organisation", Applicant: cast.Taxpayer.Token,
	})
	income := activateSuspensionJourneyType(t, j.a, j.fx, "income_tax", false)
	paymentFamilyDrain(t, j.a)
	j.vatAccount = j.accountRef(t, j.fx.VAT.Reference)
	j.incomeAcct = j.accountRef(t, income.Reference)
	if j.vatAccount == j.incomeAcct {
		t.Fatalf("VAT and income tax share account %s", j.vatAccount)
	}
}

func (j *jp07Journey) collectionAccount(t *testing.T) string {
	t.Helper()
	for _, bank := range j.a.pack.Accounting.BankAccounts {
		if bank.Purpose == "collection" {
			return bank.Code
		}
	}
	t.Fatal("pack has no collection bank account")
	return ""
}

func (j *jp07Journey) accountRef(t *testing.T, registration string) string {
	t.Helper()
	resp := journeyCall(t, j.a, "taxpayer accounts", http.MethodGet,
		"/api/v1/registrations/"+registration+"/taxpayer-accounts", cast.Taxpayer.Token, "")
	accounts := journeyDecodeResponse[[]struct {
		Reference string `json:"account_reference"`
	}](t, "taxpayer accounts", resp, http.StatusOK)
	if len(accounts) != 1 || accounts[0].Reference == "" {
		t.Fatalf("registration %s accounts = %+v, want one account", registration, accounts)
	}
	return accounts[0].Reference
}

func (j *jp07Journey) fileOrder(t *testing.T, day string, amountMinor int64, wantAmount, key string) string {
	t.Helper()
	clock := newFilingClock(t, j.a)
	clock.atLocal(day, "09:00:00")
	clock.runDailyWork()
	obligation := filingOpenObligation(t, j.a, cast.Taxpayer.Token, j.fx.VAT.Reference)
	opened := filingOpenReturn(t, j.a, cast.Taxpayer.Token, obligation.Reference)
	body := journeyBody(t, jp07StepSaveDraft, map[string]any{
		"revision": opened.Revision, "fields": j.draftFields(amountMinor),
	})
	journeyStatus(t, jp07StepSaveDraft,
		j.a.filingSubmitCall(t, jp07StepSaveDraft, http.MethodPut,
			"/api/v1/returns/"+opened.Reference+"/draft", cast.Taxpayer.Token, body, ""),
		http.StatusOK)
	submitted := j.a.filingSubmitCall(t, "submit return", http.MethodPost,
		"/api/v1/returns/"+opened.Reference+"/submission", cast.Taxpayer.Token,
		`{"acknowledged_warnings":[]}`, key)
	journeyStatus(t, "submit return", submitted, http.StatusCreated)
	paymentFamilyDrain(t, j.a)
	return j.newOrder(t, wantAmount)
}

func (j *jp07Journey) draftFields(amountMinor int64) map[string]any {
	return map[string]any{
		"box_01_std_sales":   bankFileAmount(j.a.pack, amountMinor*20),
		"box_02_output_vat":  bankFileAmount(j.a.pack, amountMinor*2),
		"box_03_input_vat":   bankFileAmount(j.a.pack, amountMinor),
		"box_04_import_vat":  bankFileAmount(j.a.pack, 0),
		"box_05_net_tax_due": bankFileAmount(j.a.pack, amountMinor),
	}
}

func (j *jp07Journey) orders(t *testing.T) []paymentsmodule.PaymentOrder {
	t.Helper()
	resp := journeyCall(t, j.a, "list payment orders", http.MethodGet,
		"/api/v1/taxpayer-accounts/"+j.vatAccount+"/payment-orders", cast.Taxpayer.Token, "")
	return journeyDecodeResponse[[]paymentsmodule.PaymentOrder](t, "list payment orders",
		resp, http.StatusOK)
}

func (j *jp07Journey) newOrder(t *testing.T, wantAmount string) string {
	t.Helper()
	found := ""
	for _, order := range j.orders(t) {
		if j.seenOrders[order.Reference] {
			continue
		}
		if found != "" {
			t.Fatalf("more than one new payment order appeared: %s and %s", found, order.Reference)
		}
		if order.State != paymentsmodule.PaymentOrderStateIssued || order.Amount != wantAmount {
			t.Fatalf("new payment order = %+v, want issued %s", order, wantAmount)
		}
		found = order.Reference
	}
	if found == "" {
		t.Fatal("no new payment order was issued")
	}
	j.seenOrders[found] = true
	return found
}

func (j *jp07Journey) stepIntradayBeforeClear(t *testing.T) {
	t.Helper()
	lines := []paymentFileLine{
		{
			Reference: jp07EntryOne, ValueOn: jp07FirstValueDay, AmountMinor: jp07Minor500,
			Text: "Payment one", CreditorReference: j.first,
		},
		{
			Reference: jp07EntryTwo, ValueOn: jp07FirstValueDay, AmountMinor: jp07Minor500,
			Text: "Payment two", CreditorReference: j.second,
		},
	}
	j.intraday = camt052Intraday(j.a.pack, camt052Spec{
		SequenceNo: 2, CreatedOn: jp07FirstValueDay, Lines: lines,
	})
	loadBankFile(t, j.a, cast.TreasuryOfficer.Token, j.account, j.intraday)
	paymentFamilyDrain(t, j.a)
	j.paymentOne = j.paymentForOrder(t, j.first)
	j.paymentTwo = j.paymentForOrder(t, j.second)
	j.assertPayment(t, j.paymentOne, paymentsmodule.PaymentStateReceived, jp07Amount500, jp07EntryOne)
	j.assertPayment(t, j.paymentTwo, paymentsmodule.PaymentStateReceived, jp07Amount500, jp07EntryTwo)
	if got := j.evidenceCount(t); got != 0 {
		t.Fatalf("evidence messages before clearing = %d, want 0", got)
	}
	if got := len(j.receipts(t)); got != 0 {
		t.Fatalf("ledger receipts before clearing = %d, want 0", got)
	}
}

func (j *jp07Journey) stepCancelBeforeClear(t *testing.T) {
	t.Helper()
	before := readJSONCount(t, j.a.services.PaymentsStore, jp07OutboxTotalSQL)
	body := journeyBody(t, jp07StepCancelFirst, map[string]any{"reason": jp07Reason})
	resp := journeyCall(t, j.a, jp07StepCancelFirst, http.MethodPost,
		j.cancelPath(j.paymentOne), cast.PaymentsOfficer.Token, body)
	cancelled := journeyDecodeResponse[paymentsmodule.Payment](t, jp07StepCancelFirst,
		resp, http.StatusOK)
	if cancelled.Reference != j.paymentOne || cancelled.State != paymentsmodule.PaymentStateCancelled ||
		cancelled.Amount != jp07Amount500 {
		t.Fatalf("cancelled payment = %+v, want cancelled %s", cancelled, j.paymentOne)
	}
	if after := readJSONCount(t, j.a.services.PaymentsStore, jp07OutboxTotalSQL); after != before {
		t.Fatalf("cancel changed outbox rows from %d to %d", before, after)
	}
	page := j.timeline(t, j.paymentOne)
	if len(page.Entries) != 1 {
		t.Fatalf("cancel history records = %d, want 1: %+v", len(page.Entries), page.Entries)
	}
	entry := page.Entries[0]
	if entry.Action != jp07CancelAction || entry.Reason != jp07Reason ||
		entry.PreviousState != paymentsmodule.PaymentStateReceived ||
		entry.NextState != paymentsmodule.PaymentStateCancelled {
		t.Fatalf("cancel history record = %+v", entry)
	}
}

func (j *jp07Journey) timeline(t *testing.T, payment string) audit.TimelinePage {
	t.Helper()
	query := url.Values{}
	query.Set("target_type", jp07TimelineTarget)
	query.Set("target", payment)
	resp := journeyCall(t, j.a, "payment history", http.MethodGet,
		"/api/v1/audit/timeline?"+query.Encode(), testTokenAuditorA, "")
	return journeyDecodeResponse[audit.TimelinePage](t, "payment history", resp, http.StatusOK)
}

func (j *jp07Journey) stepStatementClearsSecond(t *testing.T) {
	t.Helper()
	line := paymentFileLine{
		Reference: jp07EntryTwo, ValueOn: jp07FirstValueDay, AmountMinor: jp07Minor500,
		Text: "Payment two", CreditorReference: j.second,
	}
	statement := camt053Statement(j.a.pack, camt053Spec{
		StatementOn: jp07SecondStatementOn, OpeningMinor: 0, Lines: []paymentFileLine{line},
	})
	loadBankFile(t, j.a, cast.TreasuryOfficer.Token, j.account, statement)
	paymentFamilyDrain(t, j.a)
	j.assertPayment(t, j.paymentTwo, paymentsmodule.PaymentStateCleared, jp07Amount500, jp07EntryTwo)
	if got := j.evidenceCount(t); got != 1 {
		t.Fatalf("evidence messages after clearing second = %d, want 1", got)
	}
	if got := j.paymentEvidenceCount(t, j.paymentTwo); got != 1 {
		t.Fatalf("evidence messages for second order = %d, want 1", got)
	}
}

func (j *jp07Journey) stepStatementThenNotification(t *testing.T) {
	t.Helper()
	j.third = j.fileOrder(t, jp07ThirdReturnDay, jp07Minor250, jp07Amount250, "jp07-return-3")
	line := paymentFileLine{
		Reference: jp07EntryThree, ValueOn: jp07ThirdValueDay, AmountMinor: jp07Minor250,
		Text: "Payment three", CreditorReference: j.third,
	}
	statement := camt053Statement(j.a.pack, camt053Spec{
		SequenceNo: 2, StatementOn: jp07ThirdStatementOn, OpeningMinor: 50000,
		Lines: []paymentFileLine{line},
	})
	loadBankFile(t, j.a, cast.TreasuryOfficer.Token, j.account, statement)
	paymentFamilyDrain(t, j.a)
	j.paymentThree = j.paymentForOrder(t, j.third)
	j.assertPayment(t, j.paymentThree, paymentsmodule.PaymentStateCleared, jp07Amount250, jp07EntryThree)
	j.assertTotals(t, 3, 2)
	if got := j.paymentEvidenceCount(t, j.paymentThree); got != 1 {
		t.Fatalf("evidence messages for third order = %d, want 1", got)
	}

	notification := camt054Notification(j.a.pack, camt054Spec{
		SequenceNo: 1, CreatedOn: jp07ThirdValueDay, Lines: []paymentFileLine{line},
	})
	loadBankFile(t, j.a, cast.TreasuryOfficer.Token, j.account, notification)
	paymentFamilyDrain(t, j.a)
	j.assertTotals(t, 3, 2)
	if got := j.paymentEvidenceCount(t, j.paymentThree); got != 1 {
		t.Fatalf("evidence messages after notification = %d, want 1", got)
	}
	if got := j.paymentForOrder(t, j.third); got != j.paymentThree {
		t.Fatalf("notification created another payment %s, want %s", got, j.paymentThree)
	}
}

func (j *jp07Journey) stepNotificationThenShortStatement(t *testing.T) {
	t.Helper()
	j.fourth = j.fileOrder(t, jp07FourthReturnDay, jp07Minor1000, jp07Amount1000, "jp07-return-4")
	notificationLine := paymentFileLine{
		Reference: jp07EntryFour, ValueOn: jp07FourthValueDay, AmountMinor: jp07Minor1000,
		Text: "Payment four", CreditorReference: j.fourth,
	}
	notification := camt054Notification(j.a.pack, camt054Spec{
		SequenceNo: 1, CreatedOn: jp07FourthValueDay, Lines: []paymentFileLine{notificationLine},
	})
	loadBankFile(t, j.a, cast.TreasuryOfficer.Token, j.account, notification)
	paymentFamilyDrain(t, j.a)
	j.paymentFour = j.paymentForOrder(t, j.fourth)
	j.assertPayment(t, j.paymentFour, paymentsmodule.PaymentStateReceived, jp07Amount1000, jp07EntryFour)

	statementLine := paymentFileLine{
		Reference: jp07EntryFour, ValueOn: jp07FourthValueDay, AmountMinor: j.minor(t, jp07Amount900),
		Text: "Payment four short", CreditorReference: j.fourth,
	}
	statement := camt053Statement(j.a.pack, camt053Spec{
		SequenceNo: 3, StatementOn: jp07FourthStatementOn, OpeningMinor: 75000,
		Lines: []paymentFileLine{statementLine},
	})
	loadBankFile(t, j.a, cast.TreasuryOfficer.Token, j.account, statement)
	paymentFamilyDrain(t, j.a)
	j.assertPayment(t, j.paymentFour, paymentsmodule.PaymentStateReceived, jp07Amount1000, jp07EntryFour)
	wantLine := fmt.Sprintf("unmatched:amount_differs:%d", j.minor(t, jp07Amount900))
	if got := readJSONString(t, j.a.services.PaymentsStore, jp07LatestBankLineSQL,
		j.account, jp07EntryFour); got != wantLine {
		t.Fatalf("short statement line = %q, want %q", got, wantLine)
	}
	j.assertTotals(t, 4, 2)
	if got := j.paymentEvidenceCount(t, j.paymentFour); got != 0 {
		t.Fatalf("evidence messages for fourth order = %d, want 0", got)
	}
}

func (j *jp07Journey) stepReplaysAndRefusals(t *testing.T) {
	t.Helper()
	before := readJSONCount(t, j.a.services.PaymentsStore, jp07PaymentTotalSQL)

	conflict := journeyCall(t, j.a, jp07StepCancelClear, http.MethodPost,
		j.cancelPath(j.paymentTwo), cast.PaymentsOfficer.Token,
		journeyBody(t, jp07StepCancelClear, map[string]any{"reason": jp07Reason}))
	journeyConflict(t, jp07StepCancelClear, conflict, jp07StatePointer, jp07AlreadyCleared)

	missing := journeyCall(t, j.a, "cancel without reason", http.MethodPost,
		j.cancelPath(j.paymentTwo), cast.PaymentsOfficer.Token, "{}")
	journeyAssertIssue(t, "cancel without reason", missing, jp07ReasonPointer, jp07ReasonRequired, "")

	replay := uploadBankFile(t, j.a, cast.TreasuryOfficer.Token, j.account,
		j.intraday, http.StatusConflict)
	journeyConflict(t, "reload intraday report", replay, jp07StatementPointer, jp07AlreadyLoaded)

	if after := readJSONCount(t, j.a.services.PaymentsStore, jp07PaymentTotalSQL); after != before {
		t.Fatalf("replay created payments: before=%d after=%d", before, after)
	}
}

func (j *jp07Journey) assertLedgerAndOrders(t *testing.T) {
	t.Helper()
	receipts := j.receipts(t)
	var fiveHundred, ledgerTotal int64
	for _, receipt := range receipts {
		ledgerTotal += j.minor(t, receipt.Amount)
		if receipt.Amount == jp07Amount500 {
			fiveHundred++
			if receipt.PaymentReference != j.paymentTwo+jp07PartSuffix {
				t.Fatalf("500 receipt payment reference = %q, want %q",
					receipt.PaymentReference, j.paymentTwo+jp07PartSuffix)
			}
		}
	}
	if fiveHundred != 1 {
		t.Fatalf("receipts of %s = %d, want 1: %+v", jp07Amount500, fiveHundred, receipts)
	}
	var clearedTotal int64
	for _, reference := range []string{j.paymentOne, j.paymentTwo, j.paymentThree, j.paymentFour} {
		payment := j.readPayment(t, reference)
		if payment.State == paymentsmodule.PaymentStateCleared {
			clearedTotal += j.minor(t, payment.Amount)
		}
	}
	if len(receipts) != 2 || ledgerTotal != clearedTotal {
		t.Fatalf("ledger receipts total=%d count=%d, Payments cleared total=%d",
			ledgerTotal, len(receipts), clearedTotal)
	}

	resp := journeyCall(t, j.a, "read first order", http.MethodGet,
		strings.Replace(paymentsmodule.PaymentOrderPath, "{order}", j.first, 1),
		cast.Taxpayer.Token, "")
	order := journeyDecodeResponse[paymentsmodule.PaymentOrder](t, "read first order",
		resp, http.StatusOK)
	if order.State != paymentsmodule.PaymentOrderStateIssued || order.Amount != jp07Amount500 {
		t.Fatalf("first order = %+v, want issued %s", order, jp07Amount500)
	}
}

func (j *jp07Journey) receipts(t *testing.T) []accounting.ReceiptSummary {
	t.Helper()
	resp := journeyCall(t, j.a, "ledger receipts", http.MethodGet,
		"/api/v1/taxpayer-accounts/"+j.vatAccount+"/receipts", cast.Taxpayer.Token, "")
	return journeyDecodeResponse[[]accounting.ReceiptSummary](t, "ledger receipts",
		resp, http.StatusOK)
}

func (j *jp07Journey) readPayment(t *testing.T, reference string) paymentsmodule.Payment {
	t.Helper()
	resp := journeyCall(t, j.a, "read payment", http.MethodGet,
		strings.Replace(paymentsmodule.PaymentPath, "{payment}", reference, 1),
		cast.PaymentsOfficer.Token, "")
	return journeyDecodeResponse[paymentsmodule.Payment](t, "read payment", resp, http.StatusOK)
}

func (j *jp07Journey) assertPayment(t *testing.T, reference, state, amount, entry string) {
	t.Helper()
	payment := j.readPayment(t, reference)
	if payment.Reference != reference || payment.State != state || payment.Amount != amount ||
		payment.BankAccount != j.account || payment.EntryReference != entry {
		t.Fatalf("payment %s = %+v, want %s %s %s", reference, payment, state, amount, entry)
	}
}

func (j *jp07Journey) paymentForOrder(t *testing.T, order string) string {
	t.Helper()
	if got := readJSONCount(t, j.a.services.PaymentsStore, jp07OrderPaymentCountSQL, order); got != 1 {
		t.Fatalf("payments for order %s = %d, want 1", order, got)
	}
	return readJSONString(t, j.a.services.PaymentsStore, jp07OrderPaymentRefSQL, order)
}

func (j *jp07Journey) evidenceCount(t *testing.T) int64 {
	t.Helper()
	return readJSONCount(t, j.a.services.PaymentsStore,
		`SELECT count(*) FROM payments.outbox WHERE event_type = $1`,
		paymentsmodule.PaymentClearedType)
}

func (j *jp07Journey) paymentEvidenceCount(t *testing.T, payment string) int64 {
	t.Helper()
	return readJSONCount(t, j.a.services.PaymentsStore,
		`SELECT count(*) FROM payments.outbox
		 WHERE event_type = $1 AND data->>'payment_reference' = $2`,
		paymentsmodule.PaymentClearedType, payment+jp07PartSuffix)
}

func (j *jp07Journey) assertTotals(t *testing.T, payments, evidence int64) {
	t.Helper()
	if got := readJSONCount(t, j.a.services.PaymentsStore, jp07PaymentTotalSQL); got != payments {
		t.Fatalf("payments stored = %d, want %d", got, payments)
	}
	if got := j.evidenceCount(t); got != evidence {
		t.Fatalf("evidence messages = %d, want %d", got, evidence)
	}
}

func (j *jp07Journey) cancelPath(payment string) string {
	return strings.Replace(paymentsmodule.PaymentCancellationPath, "{payment}", payment, 1)
}

func (j *jp07Journey) minor(t *testing.T, raw string) int64 {
	t.Helper()
	money, err := j.a.pack.Money(raw)
	if err != nil {
		t.Fatalf("parse amount %q: %v", raw, err)
	}
	return money.MinorUnits()
}
