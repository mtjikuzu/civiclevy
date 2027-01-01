package e2e

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/registration"
)

// ndAccount reads the ledger's balance answer for one registration.
func ndAccount(t *testing.T, a *app, taxpayerRef, registrationRef string) accounting.BalanceSnapshot {
	t.Helper()
	for _, account := range epConsolidatedBalance(t, a, taxpayerRef).Accounts {
		if account.Registration == registrationRef {
			return account
		}
	}
	t.Fatalf("balance answer names no account for %s", registrationRef)
	return accounting.BalanceSnapshot{}
}

// ndAssertWaiting expects tax that is posted, not yet due and unpaid: no debit,
// no arrears, and the whole amount in the not yet due figure.
func ndAssertWaiting(t *testing.T, a *app, taxpayerRef, registrationRef string) {
	t.Helper()
	account := ndAccount(t, a, taxpayerRef, registrationRef)
	if account.Kind != a1sKindNone || account.Amount != epZero || account.Debit != epZero ||
		account.Unpaid || account.NotYetDue != epTaxAmount {
		t.Fatalf("balance of a posted return before its due day = %+v, want kind none and %s not yet due", account, epTaxAmount)
	}
}

// TestNotYetDueJourneyDeregistrationWaitsAndSuspensionAndTransferShowIt files
// a return that falls due in 15 days and leaves it unpaid. Deregistration is
// blocked with the amount until the tax is paid, while suspension and office
// transfer go ahead and show the officer the amount that is not yet due.
func TestNotYetDueJourneyDeregistrationWaitsAndSuspensionAndTransferShowIt(t *testing.T) {
	t.Parallel()
	a := epStartApp(t, "not-yet-due-journey")
	closing := registerAndApproveTaxpayer(t, a, registrationSetup{Applicant: testTokenApplicant1})
	closing.VAT = activateVAT(t, a, closing, testTokenApplicant1, testTokenCheckerA)
	party := a1sNewParty(t, a, closing, testTokenApplicant1)
	verifyClosurePayout(t, a, party.taxpayerRef)
	moving := a1sRegisterOrganisation(t, a)
	a.dispatchPass(t)

	period := epFileReturn(t, a, testTokenApplicant1, closing.VAT.Reference, "ND-CLOSE")
	epFileReturn(t, a, testTokenApplicant2, moving.vat.reference, "ND-MOVE")
	ndAssertWaiting(t, a, party.taxpayerRef, closing.VAT.Reference)
	ndAssertWaiting(t, a, moving.taxpayerRef, moving.vat.reference)

	// Office transfer is not blocked and hands over with the amount shown.
	handed := a1sApproveTransfer(t, a, a1sOpenRelocation(t, a, moving))
	warning, ok := a1sBalanceWarning(handed.Warnings, a1sVAT)
	if !ok || warning.Unavailable || warning.NotYetDue != epTaxAmount || warning.BalanceKind != "" || warning.Amount != "" {
		t.Fatalf("transfer warnings = %+v, want a balance warning showing only %s not yet due", handed.Warnings, epTaxAmount)
	}

	// Suspension is not blocked: the balance gate passes and records the amount.
	caseRef := a1sOpenSuspensionCase(party.vat)
	check := a1sRecordGate(t, a, caseRef, a1sBalancesGate)
	if check.Outcome != a1sPassed {
		t.Fatalf("suspension balance gate = %+v, want passed with tax not yet due", check)
	}
	a1sAssertGateDetail(t, check, map[string]any{a1sKindField: a1sKindNone, a1sAmount: epZero, "not_yet_due": epTaxAmount})
	withdrawn := journeyCall(t, a, "withdraw suspension case", http.MethodPost,
		a1sSuspensionCases+caseRef+"/withdraw", a1sCheckerToken,
		journeyBody(t, "withdraw suspension case", map[string]any{"reason": "closing instead"}))
	journeyStatus(t, "withdraw suspension case", withdrawn, http.StatusOK)

	// Deregistration waits: the gate fails with the reason and the amount, on
	// the proposal, on the daily recheck and on approval.
	requestRef, clearance := a1tProposeDeregistration(t, a, closing.TIN, "CESS-ND-JOURNEY")
	gate := a1tBalanceGate(t, clearance)
	if gate.Outcome != registration.SuspensionCheckFailed || gate.Reason != registration.DeregistrationReasonPostedNotYetDue {
		t.Fatalf("balance gate with tax not yet due = %+v, want failed posted_not_yet_due", gate)
	}
	if entry := a1tBalanceEntry(t, gate, a1sVAT); entry["not_yet_due"] != epTaxAmount || entry["kind"] != registration.BalanceKindNone {
		t.Fatalf("vat balance entry = %+v, want %s not yet due", entry, epTaxAmount)
	}
	newFilingClock(t, a).runDailyWork()
	recheck, err := a.services.Registration.GetDeregistrationClearance(t.Context(), requestRef)
	if err != nil {
		t.Fatalf("read deregistration clearance: %v", err)
	}
	if gate := a1tBalanceGate(t, recheck); gate.Reason != registration.DeregistrationReasonPostedNotYetDue {
		t.Fatalf("balance gate after the daily recheck = %+v, want posted_not_yet_due", gate)
	}
	approvePath := fmt.Sprintf("/api/v1/taxpayers/%s/status-requests/%s/approve", closing.TIN, requestRef)
	refused := journeyCall(t, a, "approve deregistration while unpaid", http.MethodPost, approvePath,
		testTokenCheckerA, `{"revision":1,"reason":"clearance passed"}`)
	journeyStatus(t, "approve deregistration while unpaid", refused, http.StatusConflict)
	if got := readJSONString(t, a.store, `SELECT status FROM taxpayer WHERE reference = $1`, party.taxpayerRef); got == "deregistered" {
		t.Fatalf("taxpayer status = %q, want it to stay open while the tax is unpaid", got)
	}

	// Once the tax is paid the same gate passes and approval completes.
	(&jp20World{a: a}).payReturn(t, party.vat.accountRef(), period, "PAY-ND-CLOSE", 1500000)
	epAssertSettled(t, a, party.taxpayerRef, closing.VAT.Reference)
	if got := ndAccount(t, a, party.taxpayerRef, closing.VAT.Reference).NotYetDue; got != epZero {
		t.Fatalf("not yet due after payment = %s, want %s", got, epZero)
	}
	newFilingClock(t, a).runDailyWork()
	paid, err := a.services.Registration.GetDeregistrationClearance(t.Context(), requestRef)
	if err != nil {
		t.Fatalf("read deregistration clearance after payment: %v", err)
	}
	if gate := a1tBalanceGate(t, paid); gate.Outcome != registration.SuspensionCheckPassed ||
		gate.Reason != registration.DeregistrationReasonZeroBalance {
		t.Fatalf("balance gate after payment = %+v, want passed zero_balance", gate)
	}
	approved := journeyCall(t, a, "approve deregistration", http.MethodPost, approvePath,
		testTokenCheckerA, `{"revision":1,"reason":"clearance passed"}`)
	journeyStatus(t, "approve deregistration", approved, http.StatusOK)
	if got := readJSONString(t, a.store, `SELECT status FROM taxpayer WHERE reference = $1`, party.taxpayerRef); got != "deregistered" {
		t.Fatalf("taxpayer status = %q, want deregistered", got)
	}
	a.finishDelivery(t)
}
