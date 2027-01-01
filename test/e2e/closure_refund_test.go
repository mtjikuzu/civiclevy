package e2e

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/registration"
)

// TestClosureRefundClaimOpensFromRegistryTaskAndConfirmsSettlement proves the
// registry's refund clearance task opens one Payment claim and a paid claim is
// confirmed so the registry's next daily recheck passes the balance gate.
func TestClosureRefundClaimOpensFromRegistryTaskAndConfirmsSettlement(t *testing.T) {
	t.Parallel()
	a := a1sStartApp(t, "closure-refund-claim", testInstant)
	party := a1sRegisterIndividual(t, a)
	a.syncFiling(t)
	a1sApplyHandoff(t, a, party.vat.firstPosting(a1sKindCredit, -10000, ""))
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

	// Deliver the reservation acknowledgement before advancing the claim
	// to the queued state for the settlement fixture.
	a.dispatchPass(t)
	if _, err := a.services.PaymentsStore.Exec(t.Context(), `UPDATE payments.refund_claim
		SET state='queued', net_residual_minor=amount_minor, voucher_number='V-CLOSURE'
		WHERE reference=$1`, claimRef); err != nil {
		t.Fatal(err)
	}
	now := a.clock.Now().UTC()
	err = a.accountingStore.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return accountingcontract.AppendReply(ctx, tx, "closure-settled:"+claimRef,
			"refund_settled", claimRef, now, accounting.RefundJournal{
				PaymentReply:    accounting.PaymentReply{PayloadSchema: domain.VersionOne("RefundSettled")},
				RefundReference: claimRef, JournalReference: "JRN-CLOSURE",
			})
	})
	if err != nil {
		t.Fatal(err)
	}
	a.dispatchPass(t)
	if got := readJSONString(t, a.services.PaymentsStore,
		`SELECT state FROM payments.refund_claim WHERE reference=$1`, claimRef); got != "paid" {
		t.Fatalf("claim state after settlement = %q, want paid", got)
	}
	if got := readJSONString(t, a.store,
		`SELECT state FROM deregistration_refund_request WHERE reference=$1`, registryRef); got != registration.DeregistrationRefundStateConfirmed {
		t.Fatalf("registry refund state after confirmation = %q, want confirmed", got)
	}
	releaseClosureReservation(t, a, claimRef)

	j30DailyRun(t, a, now.Format(time.DateOnly))
	clearance, err = a.services.Registration.GetDeregistrationClearance(t.Context(), caseRef)
	if err != nil {
		t.Fatal(err)
	}
	gate := a1tBalanceGate(t, clearance)
	if gate.Outcome != registration.SuspensionCheckPassed ||
		gate.Reason != registration.DeregistrationReasonCreditRefundConfirmed {
		t.Fatalf("balance gate after confirmation = %+v, want passed credit_refund_confirmed", gate)
	}
	a.finishDelivery(t)
}

// releaseClosureReservation returns the active credit reservation to the
// account so the test leaves a remaining credit balance while the refund is
// confirmed.
func releaseClosureReservation(t *testing.T, a *app, reference string) {
	t.Helper()
	err := a.accountingStore.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE accounting.credit_reservation
			SET state='released', revision=2, ended_at=reserved_at
			WHERE reference=$1 AND state='active'`, reference)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}
