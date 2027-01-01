package e2e

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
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

func finishMoneyJourney(t *testing.T, a *app) {
	t.Helper()
	a.finishDelivery(t)
	head, err := audit.ReadChainHead(t.Context(), a.store)
	if err != nil || head.Position == 0 {
		t.Fatalf("read audit head: %+v, %v", head, err)
	}
	if err := audit.VerifyChain(t.Context(), a.store, head); err != nil {
		t.Fatal(err)
	}
}

func fileAndCollectVAT(t *testing.T, w *jp20World, minor int64) *a1sParty {
	t.Helper()
	a := w.a
	p := a1sRegisterIndividual(t, a)
	a.finishDelivery(t)
	verifyClosurePayout(t, a, p.taxpayerRef)
	period := epFileReturn(t, a, p.owner, p.vat.reference, "mp-final")
	clk := newFilingClock(t, a)
	clk.atLocal(epDueDay, "09:00:00")
	clk.runDailyWork()
	debt := mpAccount(t, a, p.taxpayerRef, p.vat.reference)
	if debt.Kind != a1sKindDebit || debt.Amount != epTaxAmount || debt.Credit != epZero {
		t.Fatalf("balance on the due day = %+v, want a debit of %s", debt, epTaxAmount)
	}
	requireJourneyEqual(t, "before payment", mpReturnLiabilities(t, a), "open:0")
	w.payReturn(t, p.vat.accountRef(), period, "PAY-MP-FINAL", minor)
	assertBankReceipt(t, a)
	return p
}

func paidVAT(t *testing.T, a *app) *a1sParty {
	t.Helper()
	p := fileAndCollectVAT(t, &jp20World{a: a}, 1500000)
	requireJourneyEqual(t, "after payment", mpReturnLiabilities(t, a), "settled:1500000")
	epAssertSettled(t, a, p.taxpayerRef, p.vat.reference)
	return p
}

func closeSettledAccount(t *testing.T, p *a1sParty, maker, checker string) {
	t.Helper()
	a := p.a
	caseRef, clearance := proposeClosure(t, a, p.tin, "CESS-MP-FINAL", maker)
	if gate := a1tBalanceGate(t, clearance); gate.Outcome != registration.SuspensionCheckPassed || gate.Reason != registration.DeregistrationReasonZeroBalance {
		t.Fatalf("balance gate = %+v, want passed zero_balance", gate)
	}
	approved := journeyCall(t, a, "approve deregistration", http.MethodPost,
		fmt.Sprintf("/api/v1/taxpayers/%s/status-requests/%s/approve", p.tin, caseRef), checker, `{"revision":1,"reason":"clearance passed"}`)
	journeyStatus(t, "approve deregistration", approved, http.StatusOK)
	a.finishDelivery(t)
	requireJourneyEqual(t, "taxpayer status", readJSONString(t, a.store, `SELECT status FROM taxpayer WHERE reference=$1`, p.taxpayerRef), "deregistered")
}

func TestMoneyPathJourneyFilePayDeregisterFinalReturn(t *testing.T) {
	t.Parallel()
	a := epStartApp(t, "money-path-final")
	p := paidVAT(t, a)
	closeSettledAccount(t, p, testTokenMakerA, testTokenCheckerA)
	clk := newFilingClock(t, a)
	// The final period opens the day after cessation; its return is filed and
	// posted by the real ledger as a second liability.
	clk.atLocal("2027-01-21", "09:00:00")
	clk.runDailyWork()
	final := filingOpenObligation(t, a, testTokenApplicant1, p.vat.reference)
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
	if account := mpAccount(t, a, p.taxpayerRef, p.vat.reference); account.NotYetDue != epTaxAmount {
		t.Fatalf("balance after the final return = %+v, want %s posted and not yet due", account, epTaxAmount)
	}
	finishMoneyJourney(t, a)
}

func assertBankReceipt(t *testing.T, a *app) {
	t.Helper()
	requireJourneyEqual(t, "cleared bank payments", readJSONCount(t, a.services.PaymentsStore,
		`SELECT count(*) FROM payments.payment WHERE state='cleared'`), int64(1))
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

const (
	mpCredit    = "60000.00"
	mpHoldQuery = `SELECT c.credit_reference || ':' || h.state FROM accounting.hold h
		JOIN accounting.credit c ON c.id = h.credit_id WHERE h.kind = 'refund_verify'`
)

func filedRefund(t *testing.T, a *app) (*a1sParty, jp12ClaimRequest, string) {
	t.Helper()
	p := a1sRegisterIndividual(t, a)
	a.finishDelivery(t)
	payout := recordClosurePayoutBy(t, a, p.taxpayerRef, "PAYOUT000001", paymentsmodule.PayoutAccountStateVerified, p.owner)
	newFilingClock(t, a).toDay(epFiledDay)
	ref := fileVAT(t, p, a1xRefundFields, "mp-refund-return")
	requireJourneyEqual(t, "refund verification hold", readJSONString(t, a.accountingStore, mpHoldQuery), "CR-1:active")
	account := p.vat.accountRef()
	credit := jp09Reservable(t, a, account)
	requireJourneyEqual(t, "credit held", credit.Held, mpCredit)
	return p, jp12ClaimRequest{
		Owner: p.owner, Account: account, Payout: payout,
		Amount: mpCredit, Residual: mpCredit, Key: "mp-refund",
	}, ref
}

// The flag can arrive before Accounting has posted the credit. Resolve it
// after both deliveries, regardless of which receiver ran first.
func releaseFiledHold(t *testing.T, a *app, ref string) {
	t.Helper()
	j := &jp14Journey{a: a}
	j.resolveHolds(t)
	verification := readJSONString(t, a.services.PaymentsStore,
		`SELECT reference FROM payments.refund_verification WHERE return_reference=$1 AND version=1`, ref)
	v := j.readVerification(t, verification)
	requireJourneyEqual(t, "verification state", v.State, jp14StateOpen)
	j.approveHoldRelease(t, v)
	a.finishDelivery(t)
	requireJourneyEqual(t, "released verification", j.readVerification(t, verification).State, jp14StateReleased)
	requireJourneyEqual(t, "lifted hold", readJSONString(t, a.accountingStore, mpHoldQuery), "CR-1:lifted")
}

func TestFiledRefundBeforeEffectiveDay(t *testing.T) {
	t.Parallel()
	a := epStartApp(t, "refund-too-early")
	_, in, ref := filedRefund(t, a)
	releaseFiledHold(t, a, ref)
	resp := jp09Claim(t, a, in.Owner, in.Account, in.Payout, in.Amount, in.Key)
	jp09AssertCeiling(t, "before credit takes effect", resp, jp09ReasonNetCeiling, mpCredit, epZero)
	requireJourneyEqual(t, "early claims", readJSONCount(t, a.services.PaymentsStore, `SELECT count(*) FROM payments.refund_claim`), int64(0))
	finishMoneyJourney(t, a)
}

func approvedFiledRefund(t *testing.T, a *app) (*a1sParty, paymentsmodule.RefundClaim) {
	t.Helper()
	p, in, ref := filedRefund(t, a)
	newFilingClock(t, a).atLocal(epDueDay, "09:00:00")
	claim := jp12CreateClaim(t, a, in)
	a.finishDelivery(t)
	j := &jp14Journey{a: a}
	j.assertHeldClaim(t, claim.Reference, "CR-1")
	journeyConflict(t, "approval under hold", j.claimDecision(t, claim.Reference, jp14DecisionApprove), jp14PointerCredit, jp14ReasonHoldAct)
	requireJourneyEqual(t, "reservations under hold", readJSONCount(t, a.accountingStore, `SELECT count(*) FROM accounting.credit_reservation`), int64(0))
	releaseFiledHold(t, a, ref)
	requireJourneyEqual(t, "reservation", mpRefundOutcome(t, a, claim.Reference), "refund_reserved:")
	requireJourneyEqual(t, "reserved in full", readJSONCount(t, a.accountingStore,
		`SELECT count(*) FROM accounting.credit_reservation WHERE reference=$1 AND amount_minor=6000000 AND state='active'`, claim.Reference), int64(1))

	pending := reviewClaim(t, a, claim.Reference)
	requireJourneyEqual(t, "first vote", pending.State, "pending_approval")
	requireJourneyEqual(t, "second vote role", pending.NextRole, "supervisor")
	approved := approveClaim(t, a, claim.Reference, testTokenCheckerSupervisorA)
	requireJourneyEqual(t, "second vote", approved.State, "approved")
	a.finishDelivery(t)
	jp12AssertAwaitingFunding(t, a, in, claim.Reference)

	return p, claim
}

// The filing hold and the subsequent payout review require separate decisions.
func TestMoneyPathJourneyRefundHoldReleaseReservePay(t *testing.T) {
	t.Parallel()
	a := epStartApp(t, "money-path-refund")
	p, claim := approvedFiledRefund(t, a)
	paySingleClaim(t, a, p.owner, claim.Reference, mpCredit, epDueDay)
	jp12AssertSettledPayable(t, a, claim.Reference, mpCredit, "")
	jp12AssertDisbursement(t, a, claim.Reference, mpCredit, epDueDay)
	requireJourneyEqual(t, "ledger replies", mpRefundOutcome(t, a, claim.Reference), "refund_reserved:,refund_ready:,refund_settled:")
	epAssertRefundedClean(t, a, p.taxpayerRef, p.vat.reference, "on the day the credit takes effect")
	closeSettledAccount(t, p, testTokenMakerA, testTokenCheckerA)
	if requests, tasks := epRefundRequests(t, a), epRefundTasks(t, a); requests != 0 || tasks != 0 {
		t.Fatalf("refund requests = %d, refund tasks = %d, want none", requests, tasks)
	}
	finishMoneyJourney(t, a)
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
	finishMoneyJourney(t, a)
}
