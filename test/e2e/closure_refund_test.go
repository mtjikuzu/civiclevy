package e2e

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/registration"
)

// TestClosureRefundClaimOpensFromRegistryTaskAndConfirmsSettlement proves the
// registry's refund clearance task opens one Payment claim and a paid claim is
// confirmed so the registry's next daily recheck passes the balance gate.
func TestClosureRefundClaimOpensFromRegistryTaskAndConfirmsSettlement(t *testing.T) {
	t.Parallel()
	a := epStartApp(t, "closure-refund-claim")
	bank := &jp20World{a: a}
	party := a1sRegisterIndividual(t, a)
	a.syncFiling(t)
	newFilingClock(t, a).toDay(epFiledDay)
	bank.creditAccount(t, party, "CLOSURE-CREDIT", "100.00")
	verifyClosurePayout(t, a, party.taxpayerRef)
	caseRef, clearance := a1tProposeDeregistration(t, a, party.tin, "CESS-CLOSURE-REFUND")
	if gate := a1tBalanceGate(t, clearance); gate.Reason != registration.DeregistrationReasonCreditRefundPending {
		t.Fatalf("balance gate before settlement = %+v, want credit_refund_pending", gate)
	}
	expectedKey := registration.RefundClearanceIdempotencyKey(caseRef, "vat")
	if got := readJSONString(t, a.store, `SELECT data->>'idempotency_key'
		FROM domain_events_outbox WHERE event_type='registry.tpn.refund_clearance'
		AND data->>'case_reference'=$1`, caseRef); got != expectedKey {
		t.Fatalf("refund task key = %q, want %q", got, expectedKey)
	}

	a.dispatchPass(t)
	a.dispatchPass(t)
	var claimRef, intake, claimCase, registryRef, regRef string
	var amount int64
	err := a.services.PaymentsStore.QueryRow(t.Context(), `SELECT reference,intake,case_reference,
		refund_reference,registration_reference,amount_minor FROM payments.refund_claim`).
		Scan(&claimRef, &intake, &claimCase, &registryRef, &regRef, &amount)
	if err != nil {
		t.Fatal(err)
	}
	if intake != "deregistration" || claimCase != caseRef ||
		registryRef != caseRef+"-refund-vat" || regRef != party.vat.reference || amount != 10000 {
		t.Fatalf("closure claim = %s/%s/%s/%s/%s/%d", claimRef, intake, claimCase,
			registryRef, regRef, amount)
	}

	a.finishDelivery(t)
	claim := jp12ApproveVerifyingClaim(t, a, party.owner, claimRef)
	requireJourneyEqual(t, "residual", claim.NetResidual, "100.00")
	paySingleClaim(t, a, party.owner, claimRef, "100.00", epFiledDay)
	if got := readJSONString(t, a.services.PaymentsStore,
		`SELECT state FROM payments.refund_claim WHERE reference=$1`, claimRef); got != "paid" {
		t.Fatalf("claim state after settlement = %q, want paid", got)
	}
	if got := readJSONString(t, a.store,
		`SELECT state FROM deregistration_refund_request WHERE reference=$1`, registryRef); got != registration.DeregistrationRefundStateConfirmed {
		t.Fatalf("registry refund state after confirmation = %q, want confirmed", got)
	}
	jp12AssertSettledPayable(t, a, claimRef, "100.00", "")
	// A second collection leaves a credit on the account so the recheck
	// must exercise the confirmed-refund branch even after real settlement.
	bank.creditAccount(t, party, "CLOSURE-LATER", "100.00")
	j30DailyRun(t, a, epFiledDay)
	clearance, err = a.services.Registration.GetDeregistrationClearance(t.Context(), caseRef)
	if err != nil {
		t.Fatal(err)
	}
	gate := a1tBalanceGate(t, clearance)
	if gate.Outcome != registration.SuspensionCheckPassed ||
		gate.Reason != registration.DeregistrationReasonCreditRefundConfirmed {
		t.Fatalf("balance gate after confirmation = %+v, want passed credit_refund_confirmed", gate)
	}
	finishMoneyJourney(t, a)
}
