package e2e

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/accounting/bankfile"
	simulatedpayments "github.com/mtjikuzu/civiclevy/internal/simulated/payments"
)

const (
	harnessStatementOpening = 100000
	harnessStatementClosing = 270000
	harnessPaymentReference = "PAY-P0P-STEP"
	harnessPaymentValueDate = "2026-12-15"
	harnessReceiptCountSQL  = `SELECT count(*) FROM receipt WHERE payment_reference = $1`
	harnessSuspenseCountSQL = `SELECT count(*) FROM suspense_item`
	harnessRefundReference  = "REF-P0P-HARNESS"
	harnessRefundAmount     = "60000.00"
	harnessRefundDueDay     = "2027-01-20"
	harnessRefundCredit     = -6000000
	harnessAmountField      = "amount"
)

func TestPaymentsHarnessLedgerIntakeAcceptsBuiltFiles(t *testing.T) {
	t.Parallel()
	a := startPaymentsApp(t, "paymentsharnesscamt", acceptCamtCollections)
	statementLines := threeCreditLines()
	statement := loadBankFile(t, a, cast.TreasuryOfficer.Token, bankFileAccount,
		camt053Statement(a.pack, camt053Spec{
			StatementOn: "2026-02-28", OpeningMinor: harnessStatementOpening, Lines: statementLines,
		}))
	assertStoredStatement(t, a, statement, statementLines)

	notification := loadBankFile(t, a, cast.TreasuryOfficer.Token, bankFileAccount,
		camt054Notification(a.pack, camt054Spec{Lines: []paymentFileLine{
			{Reference: "NTF-H1", ValueOn: "2026-02-13", AmountMinor: 120000, Text: "Notification receipt"},
		}}))
	assertLoadedBankFile(t, a, notification, bankfile.KindNotification, 1)

	intraday := loadBankFile(t, a, cast.TreasuryOfficer.Token, bankFileAccount,
		camt052Intraday(a.pack, camt052Spec{Lines: []paymentFileLine{
			{Reference: "INT-H1", ValueOn: "2026-02-15", AmountMinor: 50000, Text: "Intraday receipt"},
		}}))
	assertLoadedBankFile(t, a, intraday, bankfile.KindIntraday, 1)
	a.finishDelivery(t)
}

func assertStoredStatement(t *testing.T, a *app, loaded accounting.BankStatement, lines []paymentFileLine) {
	t.Helper()
	assertLoadedBankFile(t, a, loaded, bankfile.KindStatement, len(lines))
	if loaded.OpeningBalance != bankFileAmount(a.pack, harnessStatementOpening) ||
		loaded.ClosingBalance != bankFileAmount(a.pack, harnessStatementClosing) {
		t.Fatalf("statement balances = %s/%s", loaded.OpeningBalance, loaded.ClosingBalance)
	}
	for i, line := range lines {
		if loaded.Lines[i].EntryReference != line.Reference ||
			loaded.Lines[i].ValueOn != line.ValueOn ||
			loaded.Lines[i].Amount != bankFileAmount(a.pack, line.AmountMinor) {
			t.Fatalf("statement line %d = %+v, want %+v", i, loaded.Lines[i], line)
		}
	}
	var opening, closing, total int64
	err := a.accountingStore.QueryRow(t.Context(), `SELECT s.opening_balance_minor, s.closing_balance_minor,
		COALESCE(sum(l.amount_minor), 0)
		FROM bank_statement s JOIN bank_statement_line l ON l.statement_id = s.id
		WHERE s.statement_reference = $1 GROUP BY s.id`, loaded.Reference).Scan(&opening, &closing, &total)
	if err != nil || opening+total != closing {
		t.Fatalf("stored statement totals = %d + %d != %d (err=%v)", opening, total, closing, err)
	}
}

func assertLoadedBankFile(t *testing.T, a *app, loaded accounting.BankStatement, kind string, wantLines int) {
	t.Helper()
	if loaded.Reference == "" || loaded.Kind != kind || len(loaded.Lines) != wantLines {
		t.Fatalf("loaded bank file = %+v, want %s with %d lines", loaded, kind, wantLines)
	}
	if got := storedBankLineCount(t, a, loaded.Reference); got != int64(wantLines) {
		t.Fatalf("stored lines = %d, want %d", got, wantLines)
	}
}

func TestPaymentsHarnessSteppedDeliveryDecidesWhenLedgerSeesPayments(t *testing.T) {
	t.Parallel()
	a := startSimulatedPayments(t, "paymentsstepped", nil)
	sendPaymentsMessage(t, a, "step-payment", paymentMessage(simulatedpayments.ActionPaymentCleared, map[string]any{
		"payment_reference": harnessPaymentReference,
		harnessAmountField:  "125.20",
		"currency":          a.pack.Currency,
		"value_date":        harnessPaymentValueDate,
		"channel":           "bank_transfer",
		"bank_account":      bankFileAccount,
	}))
	if got := readJSONCount(t, a.accountingStore, harnessReceiptCountSQL, harnessPaymentReference); got != 0 {
		t.Fatalf("receipts before stepping = %d, want 0", got)
	}
	stepPaymentsDelivery(t, a)
	if got := readJSONCount(t, a.accountingStore, harnessReceiptCountSQL, harnessPaymentReference); got != 1 {
		t.Fatalf("receipts after stepping = %d, want 1", got)
	}
	if got := readJSONCount(t, a.accountingStore, harnessSuspenseCountSQL); got != 1 {
		t.Fatalf("suspense items after stepping = %d, want 1", got)
	}
	a.finishDelivery(t)
}

func TestPaymentsHarnessRefundLedgerReadsReservationAndPayable(t *testing.T) {
	t.Parallel()
	a := startSimulatedPayments(t, "paymentsrefundledger", nil)
	party := a1sRegisterIndividual(t, a)
	a.dispatchPass(t)
	a1sApplyHandoff(t, a, party.vat.firstPosting("refund-claim", harnessRefundCredit, harnessRefundDueDay))
	account := party.vat.accountRef()
	sendPaymentsMessage(t, a, "reserve-refund", paymentMessage("refund_reservation_requested", map[string]any{
		"refund_reference":  harnessRefundReference,
		"account_reference": account,
		harnessAmountField:  harnessRefundAmount,
	}))
	stepPaymentsDelivery(t, a)
	assertRefundLedger(t, refundLedger(t, a, harnessRefundReference), "active", "", harnessRefundAmount)

	sendPaymentsMessage(t, a, "approve-refund", paymentMessage("refund_approved", map[string]any{
		"refund_reference": harnessRefundReference,
		harnessAmountField: harnessRefundAmount,
	}))
	stepPaymentsDelivery(t, a)
	assertRefundLedger(t, refundLedger(t, a, harnessRefundReference),
		"consumed", "raised", harnessRefundAmount)
	a.finishDelivery(t)
}

func assertRefundLedger(t *testing.T, ledger accounting.RefundLedger, reservationState, payableState, amount string) {
	t.Helper()
	if ledger.RefundReference != harnessRefundReference || ledger.Reservation == nil ||
		ledger.Reservation.State != reservationState || ledger.Reservation.Amount != amount {
		t.Fatalf("refund ledger reservation = %+v", ledger)
	}
	if payableState == "" {
		if ledger.Payable != nil {
			t.Fatalf("refund ledger payable = %+v, want none", ledger.Payable)
		}
		return
	}
	if ledger.Payable == nil || ledger.Payable.State != payableState || ledger.Payable.Amount != amount {
		t.Fatalf("refund ledger payable = %+v, want %s %s", ledger.Payable, payableState, amount)
	}
}
