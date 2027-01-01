package e2e

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/registration"
)

// mpAccount returns the ledger's answer for one registration, read through the
// production balance route the registry and the office read.
func mpAccount(t *testing.T, a *app, taxpayerRef, registrationRef string) accounting.BalanceSnapshot {
	t.Helper()
	for _, account := range epConsolidatedBalance(t, a, taxpayerRef).Accounts {
		if account.Registration == registrationRef {
			return account
		}
	}
	t.Fatalf("balance answer names no account for %s", registrationRef)
	return accounting.BalanceSnapshot{}
}

// mpReturnLiabilities reads the ledger's return liabilities in creation order
// as settlement:allocated_minor pairs.
func mpReturnLiabilities(t *testing.T, a *app) string {
	t.Helper()
	return readJSONString(t, a.accountingStore,
		`SELECT COALESCE(string_agg(l.settlement || ':' || COALESCE(x.allocated, 0)::text, ',' ORDER BY l.id), '')
		 FROM accounting.liability l
		 LEFT JOIN (SELECT liability_id, sum(amount_minor) AS allocated
		            FROM accounting.allocation GROUP BY liability_id) x ON x.liability_id = l.id
		 WHERE l.origin = 'return'`)
}

// TestMoneyPathJourneyFilePayDeregisterFinalReturn crosses registry, Filing,
// the simulated Payments sender and the real ledger: a filed return is posted,
// payment evidence is allocated against its debt on the day it falls due, the
// taxpayer deregisters on the settled balance, and the final return still
// reaches the ledger as a new liability.
func TestMoneyPathJourneyFilePayDeregisterFinalReturn(t *testing.T) {
	t.Parallel()
	a := epStartApp(t, "money-path-final")
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{Applicant: testTokenApplicant1})
	vat := activateVAT(t, a, fx, testTokenApplicant1, testTokenCheckerA)
	a.dispatchPass(t)
	taxpayerRef := readJSONString(t, a.store, `SELECT reference FROM taxpayer WHERE tin = $1`, fx.TIN)
	verifyClosurePayout(t, a, taxpayerRef)

	// The return is filed and posted; on its due day the tax is a debt.
	epFileReturn(t, a, testTokenApplicant1, vat.Reference, "mp-final")
	clk := newFilingClock(t, a)
	clk.atLocal(epDueDay, "09:00:00")
	clk.runDailyWork()
	debt := mpAccount(t, a, taxpayerRef, vat.Reference)
	if debt.Kind != a1sKindDebit || debt.Amount != epTaxAmount || debt.Credit != epZero {
		t.Fatalf("balance on the due day = %+v, want a debit of %s", debt, epTaxAmount)
	}
	if got := mpReturnLiabilities(t, a); got != "open:0" {
		t.Fatalf("return liabilities before payment = %q, want open:0", got)
	}

	// Payment evidence from the simulated sender clears it.
	epSendPayments(t, a, "mp-pay", map[string]any{
		"message": "payment_cleared", "payment_reference": "PAY-MP-FINAL",
		"amount": epTaxAmount, "currency": a.pack.Currency, "value_date": epDueDay,
		"channel": "bank_transfer", "bank_account": "collections",
		"target": map[string]any{"registration_reference": vat.Reference, "tax_type": "vat"},
	})
	if got := mpReturnLiabilities(t, a); got != "settled:1500000" {
		t.Fatalf("return liabilities after payment = %q, want settled:1500000", got)
	}
	epAssertSettled(t, a, taxpayerRef, vat.Reference)

	// Deregistration passes the registry's balance gate on the ledger's answer.
	caseRef, clearance := a1tProposeDeregistration(t, a, fx.TIN, "CESS-MP-FINAL")
	if gate := a1tBalanceGate(t, clearance); gate.Outcome != registration.SuspensionCheckPassed ||
		gate.Reason != registration.DeregistrationReasonZeroBalance {
		t.Fatalf("balance gate = %+v, want passed zero_balance", gate)
	}
	approved := journeyCall(t, a, "approve deregistration", http.MethodPost,
		fmt.Sprintf("/api/v1/taxpayers/%s/status-requests/%s/approve", fx.TIN, caseRef),
		testTokenCheckerA, `{"revision":1,"reason":"clearance passed"}`)
	journeyStatus(t, "approve deregistration", approved, http.StatusOK)
	a.dispatchPass(t)
	a.dispatchPass(t)
	if got := readJSONString(t, a.store, `SELECT status FROM taxpayer WHERE reference = $1`, taxpayerRef); got != "deregistered" {
		t.Fatalf("taxpayer status = %q, want deregistered", got)
	}

	// The final period opens the day after cessation; its return is filed and
	// posted by the real ledger as a second liability.
	clk.atLocal("2027-01-21", "09:00:00")
	clk.runDailyWork()
	final := filingOpenObligation(t, a, testTokenApplicant1, vat.Reference)
	if !final.FinalPeriod || final.PeriodEnd != "2027-01-21" {
		t.Fatalf("open obligation = %+v, want the final period ending 2027-01-21", final)
	}
	opened := filingSaveCleanDraft(t, a, testTokenApplicant1, final.Reference)
	submitted := a.filingSubmitCall(t, "file final return", http.MethodPost,
		"/api/v1/returns/"+opened.Reference+"/submission", testTokenApplicant1,
		`{"acknowledged_warnings":[]}`, "mp-final-return")
	journeyStatus(t, "file final return", submitted, http.StatusCreated)
	a.dispatchPass(t)
	a.dispatchPass(t)
	if got := readJSONString(t, a.filingStore,
		`SELECT state FROM filing.liability_handoff WHERE "return" = $1`, opened.Reference); got != filing.HandoffStateAcknowledged {
		t.Fatalf("final return handoff state = %q, want acknowledged", got)
	}
	if got := mpReturnLiabilities(t, a); got != "settled:1500000,open:0" {
		t.Fatalf("return liabilities after the final return = %q, want settled:1500000,open:0", got)
	}
	if account := mpAccount(t, a, taxpayerRef, vat.Reference); account.NotYetDue != epTaxAmount {
		t.Fatalf("balance after the final return = %+v, want %s posted and not yet due", account, epTaxAmount)
	}
	a.finishDelivery(t)
}

// mpRefundOutcome reads what the ledger sent back to Payments for a refund as
// event_type:reason pairs in sending order.
func mpRefundOutcome(t *testing.T, a *app, refundRef string) string {
	t.Helper()
	return readJSONString(t, a.accountingStore,
		`SELECT COALESCE(string_agg(replace(event_type, 'io.civiclevy.accounting.', '') || ':' ||
		            COALESCE(data->>'reason', ''), ',' ORDER BY id), '')
		 FROM accounting.outbox WHERE subject = $1`, refundRef)
}

// TestMoneyPathJourneyRefundHoldReleaseReservePay files a refund return and
// follows its credit through Filing's verification hold, the Payments release,
// the reservation, approval and disbursement by the simulated sender, to a
// ledger and a registry that read the refund as paid.
func TestMoneyPathJourneyRefundHoldReleaseReservePay(t *testing.T) {
	t.Parallel()
	a := epStartApp(t, "money-path-refund")
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{Applicant: testTokenApplicant1})
	vat := activateVAT(t, a, fx, testTokenApplicant1, testTokenCheckerA)
	a.dispatchPass(t)
	taxpayerRef := readJSONString(t, a.store, `SELECT reference FROM taxpayer WHERE tin = $1`, fx.TIN)
	verifyClosurePayout(t, a, taxpayerRef)

	// A refund return is filed and posted; the ledger places Filing's
	// verification hold on the credit it creates.
	clk := newFilingClock(t, a)
	clk.atLocal(epFiledDay, "09:00:00")
	clk.runDailyWork()
	obligation := filingOpenObligation(t, a, testTokenApplicant1, vat.Reference)
	opened := filingOpenReturn(t, a, testTokenApplicant1, obligation.Reference)
	saved := journeyCall(t, a, "save refund draft", http.MethodPut,
		"/api/v1/returns/"+opened.Reference+"/draft", testTokenApplicant1,
		`{"revision":1,"fields":`+a1xRefundFields+`}`)
	journeyStatus(t, "save refund draft", saved, http.StatusOK)
	a1xSubmitVersion(t, a, opened.Reference, "mp-refund-return")
	a.dispatchPass(t)
	a.dispatchPass(t)
	if got := readJSONString(t, a.filingStore,
		`SELECT state FROM filing.liability_handoff WHERE "return" = $1`, opened.Reference); got != filing.HandoffStateAcknowledged {
		t.Fatalf("refund return handoff state = %q, want acknowledged", got)
	}
	const holdQuery = `SELECT c.credit_reference || ':' || h.state FROM accounting.hold h
		JOIN accounting.credit c ON c.id = h.credit_id WHERE h.kind = 'refund_verify'`
	if got := readJSONString(t, a.accountingStore, holdQuery); got != "CR-1:active" {
		t.Fatalf("refund verification hold = %q, want CR-1:active", got)
	}
	account := mpAccount(t, a, taxpayerRef, vat.Reference).Reference

	// While the hold stands, Payments cannot reserve the credit.
	reserve := map[string]any{
		"message": "refund_reservation_requested", "refund_reference": "REF-MP",
		"account_reference": account, "amount": "60000.00",
	}
	epSendPayments(t, a, "mp-reserve-held", reserve)
	if got := mpRefundOutcome(t, a, "REF-MP"); got != "instruction_refused:refund_hold_active" {
		t.Fatalf("reservation under hold answered %q, want instruction_refused:refund_hold_active", got)
	}
	if got := readJSONCount(t, a.accountingStore, `SELECT count(*) FROM accounting.credit_reservation`); got != 0 {
		t.Fatalf("reservations under hold = %d, want 0", got)
	}

	// Payments releases the hold, then the same reservation is accepted.
	epSendPayments(t, a, "mp-release", map[string]any{
		"message": "refund_hold_released", "credit_reference": "CR-1",
	})
	if got := readJSONString(t, a.accountingStore, holdQuery); got != "CR-1:lifted" {
		t.Fatalf("refund verification hold after release = %q, want CR-1:lifted", got)
	}
	epSendPayments(t, a, "mp-reserve", reserve)
	if got := readJSONCount(t, a.accountingStore,
		`SELECT count(*) FROM accounting.credit_reservation WHERE reference = 'REF-MP' AND amount_minor = 6000000`); got != 1 {
		t.Fatalf("reservations after release = %d, want 1 for 60000.00", got)
	}

	// Approval and disbursement through the simulated sender settle the refund.
	epSendPayments(t, a, "mp-approve", map[string]any{
		"message": "refund_approved", "refund_reference": "REF-MP", "amount": "60000.00",
	})
	epSendPayments(t, a, "mp-disburse", map[string]any{
		"message": "refund_disbursed", "refund_reference": "REF-MP", "amount": "60000.00", "bank_account": "refunds",
	})
	if got := readJSONCount(t, a.accountingStore,
		`SELECT count(*) FROM accounting.refund_payable WHERE refund_reference = 'REF-MP' AND state = 'settled'`); got != 1 {
		t.Fatalf("settled refund payables = %d, want 1", got)
	}
	if got := mpRefundOutcome(t, a, "REF-MP"); got != "instruction_refused:refund_hold_active,refund_reserved:,refund_ready:,refund_settled:" {
		t.Fatalf("ledger answers to Payments = %q", got)
	}

	// The credit takes effect on the due day. The ledger reads it as refunded
	// and the registry's deregistration clearance reads the same zero balance.
	clk.atLocal(epDueDay, "09:00:00")
	epAssertRefundedClean(t, a, taxpayerRef, vat.Reference, "on the day the credit takes effect")
	_, clearance := a1tProposeDeregistration(t, a, fx.TIN, "CESS-MP-REFUND")
	if gate := a1tBalanceGate(t, clearance); gate.Outcome != registration.SuspensionCheckPassed ||
		gate.Reason != registration.DeregistrationReasonZeroBalance {
		t.Fatalf("balance gate after the refund = %+v, want passed zero_balance", gate)
	}
	if requests, tasks := epRefundRequests(t, a), epRefundTasks(t, a); requests != 0 || tasks != 0 {
		t.Fatalf("refund requests = %d, refund tasks = %d, want none", requests, tasks)
	}
	a.finishDelivery(t)
}

// mpLedgerEntries reads the real ledger's assessment movements for a return in
// posting order as kind:movement[>reversed movement], with the return
// reference shortened to R.
func mpLedgerEntries(t *testing.T, a *app, returnRef string) string {
	t.Helper()
	return readJSONString(t, a.accountingStore,
		`SELECT COALESCE(string_agg(e.kind || ':' || replace(e.business_reference, $1, 'R') ||
		            COALESCE('>' || replace(r.business_reference, $1, 'R'), ''), ',' ORDER BY e.id), '')
		 FROM accounting.ledger_entry e
		 LEFT JOIN accounting.ledger_entry r ON r.id = e.reverses_entry_id
		 WHERE e.business_reference LIKE $1 || '/%'`, returnRef)
}

// mpAssertReturnBalance expects the ledger's settlement of the return's
// liability and its balance for the registration on the due day.
func mpAssertReturnBalance(t *testing.T, a *app, taxpayerRef, registrationRef, settlement, kind, amount string) {
	t.Helper()
	if got := readJSONString(t, a.accountingStore, `SELECT settlement FROM accounting.liability WHERE origin = 'return'`); got != settlement {
		t.Fatalf("liability settlement = %q, want %q", got, settlement)
	}
	if account := mpAccount(t, a, taxpayerRef, registrationRef); account.Kind != kind || account.Amount != amount {
		t.Fatalf("balance = %+v, want %s %s", account, kind, amount)
	}
}

// TestMoneyPathJourneyAmendAndCancelOnTheRealLedger files a return, amends it,
// and cancels the standing version twice, through the production dispatcher
// into the real ledger store. Each step is read back as ledger entries, the
// liability's settlement and the balance, so a reversal that is dropped,
// repeated or not paired with its post fails here.
func TestMoneyPathJourneyAmendAndCancelOnTheRealLedger(t *testing.T) {
	t.Parallel()
	a := epStartApp(t, "money-path-amend")
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{Applicant: testTokenApplicant1})
	vat := activateVAT(t, a, fx, testTokenApplicant1, testTokenCheckerA)
	a.dispatchPass(t)
	taxpayerRef := readJSONString(t, a.store, `SELECT reference FROM taxpayer WHERE tin = $1`, fx.TIN)
	if a.environment[accountingFixtureDir] != "" {
		t.Fatal("journey must run on the real ledger, not the ledger double")
	}

	clk := newFilingClock(t, a)
	clk.atLocal(epFiledDay, "09:00:00")
	clk.runDailyWork()
	obligation := filingOpenObligation(t, a, testTokenApplicant1, vat.Reference)
	ref := filingSaveCleanDraft(t, a, testTokenApplicant1, obligation.Reference).Reference
	settle := func() {
		t.Helper()
		for range 3 {
			a.dispatchPass(t)
		}
		clk.atLocal(epDueDay, "09:00:00")
	}

	// Version 1 posts 15000.00.
	journeyStatus(t, "file return", a.filingSubmitCall(t, "file return", http.MethodPost,
		filingJ19ReturnPath(ref)+"/submission", testTokenApplicant1,
		`{"acknowledged_warnings":[]}`, "mp-amend-v1"), http.StatusCreated)
	settle()
	if got := mpLedgerEntries(t, a, ref); got != "assessment:R/v1/post/1" {
		t.Fatalf("ledger after filing = %q", got)
	}
	mpAssertReturnBalance(t, a, taxpayerRef, vat.Reference, "open", a1sKindDebit, epTaxAmount)

	// The amendment reverses version 1 and posts version 2 at 12000.00.
	filingJ19Amend(t, a, ref, filingJ19Amended, filingJ19Reason)
	filingJ19SubmitVersion(t, a, ref, "mp-amend-v2", http.StatusCreated)
	settle()
	if got := mpLedgerEntries(t, a, ref); got != "assessment:R/v1/post/1,assessment_reversal:R/v1/reverse/1>R/v1/post/1,assessment:R/v2/post/1" {
		t.Fatalf("ledger after amendment = %q", got)
	}
	mpAssertReturnBalance(t, a, taxpayerRef, vat.Reference, "open", a1sKindDebit, "12000.00")

	// Cancelling the amendment reverses version 2 and restores version 1.
	a1xCancelStandingVersion(t, a, ref)
	settle()
	const restored = "assessment:R/v1/post/1,assessment_reversal:R/v1/reverse/1>R/v1/post/1,assessment:R/v2/post/1," +
		"assessment_reversal:R/v2/reverse/1>R/v2/post/1,assessment:R/v1/post/2"
	if got := mpLedgerEntries(t, a, ref); got != restored {
		t.Fatalf("ledger after the first cancellation = %q", got)
	}
	mpAssertReturnBalance(t, a, taxpayerRef, vat.Reference, "open", a1sKindDebit, epTaxAmount)

	// Cancelling the restored return reverses it and voids the liability.
	a1xCancelStandingVersion(t, a, ref)
	settle()
	if got := mpLedgerEntries(t, a, ref); got != restored+",assessment_reversal:R/v1/reverse/2>R/v1/post/2" {
		t.Fatalf("ledger after the second cancellation = %q", got)
	}
	mpAssertReturnBalance(t, a, taxpayerRef, vat.Reference, "void", a1sKindNone, epZero)
}
