package payments

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

func TestRefundDestinationRecheckedBeforeSigning(t *testing.T) {
	t.Parallel()
	env := newPayoutReleaseTestEnv(t)
	batch := prepareReleaseBatch(t, env.payoutBatchTestEnv)
	if _, err := env.store.Exec(t.Context(), `UPDATE payments.payout_account SET state='superseded' WHERE reference=$1`, env.account.Reference); err != nil {
		t.Fatal(err)
	}
	assertPayoutReleaseRefused(t, env, batch, fundingOfficer(payoutReleaseTestActor), http.StatusConflict, domain.ReasonPayoutAccountUnverified)
	if _, err := env.store.Exec(t.Context(), `UPDATE payments.payout_instruction SET state='sent' WHERE batch_reference=$1`, batch.Reference); err == nil {
		t.Fatal("database allowed send to a superseded destination")
	}
}

func TestReimbursementCancellationThenGroupReturn(t *testing.T) {
	t.Parallel()
	rt := newOperatorReimbursementRuntime(t)
	claim := rt.validatedClaim(t, "INV-RETURN", "100.00")
	first := rt.create(t, claim.Reference)
	actor := fundingOfficer(payoutReleaseTestActor)
	if _, err := rt.batches.Cancel(t.Context(), actor, "cancel", first.PayoutBatchReference); err != nil {
		t.Fatal(err)
	}
	next := rt.create(t, claim.Reference)
	if _, err := rt.batches.Release(t.Context(), actor, "release", next.PayoutBatchReference); err != nil {
		t.Fatal(err)
	}
	rt.applyOperatorReports(t, next, payoutStatusRejectedCode, "")
	if countClaimsPaid(t, rt, claim.Reference) != 0 {
		t.Fatal("paid after rejection")
	}
	consumer := NewAnswerConsumer(rt.store, rt.clock, nil)
	if err := consumeApplied(t.Context(), consumer, "paid", touristRefundPaidMessage, claim.Reference); err != nil {
		t.Fatal(err)
	}
	if got := returnedOutcomeTestCount(t, rt.store, `SELECT count(*) FROM payments.instruction WHERE message=$1 AND reference=$2`, paymentcontract.TouristReversalAction, claim.Reference); got != 1 {
		t.Fatalf("reversal count = %d", got)
	}
}

func TestTouristRetryRequiresReversalAnswer(t *testing.T) {
	t.Parallel()
	rt := newOperatorReimbursementRuntime(t)
	claim := rt.validatedClaim(t, "INV-RECALL", "100.00")
	svc := NewTouristPayoutService(TouristPayoutDeps{Store: rt.store, Pack: rt.pack, Clock: rt.clock})
	queue := func() error {
		_, err := svc.Payout(t.Context(), payoutOfficerPrincipal(), "queue", claim.Reference, TouristPayoutRequest{PayoutAccountReference: rt.account.Reference})
		return err
	}
	if err := queue(); err != nil {
		t.Fatal(err)
	}
	actor := fundingOfficer(payoutReleaseTestActor)
	b, err := rt.batches.Prepare(t.Context(), fundingOfficer(payoutBatchTestActor), "prepare", PayoutBatchRequest{Claims: []string{claim.Reference}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rt.batches.Release(t.Context(), actor, "release", b.Reference); err != nil {
		t.Fatal(err)
	}
	outcomes := NewPayoutOutcomeService(PayoutStatusDeps{Store: rt.store, Pack: rt.pack, Clock: rt.clock})
	ref := b.Instructions[0].EndToEndID
	status := payoutStatusTestXML("paid", b.Reference, payoutResultCreated, "ACCP", payoutStatusTestLine{endToEnd: ref, status: "ACSC"})
	if _, err := outcomes.Load(t.Context(), actor, "load", status); err != nil {
		t.Fatal(err)
	}
	consumer := NewAnswerConsumer(rt.store, rt.clock, nil)
	if err := consumeApplied(t.Context(), consumer, "paid", touristRefundPaidMessage, claim.Reference); err != nil {
		t.Fatal(err)
	}
	if _, err := outcomes.RecordOutcome(t.Context(), actor, "return", ref, PayoutOutcomeRequest{Outcome: PayoutOutcomeUnclaimed}); err != nil {
		t.Fatal(err)
	}
	if err := queue(); conflictReason(err) != domain.ReasonInvalidState {
		t.Fatalf("queue during reversal = %v", err)
	}
	if err := consumeApplied(t.Context(), consumer, "reversed", paymentcontract.TouristReversalAction, claim.Reference); err != nil {
		t.Fatal(err)
	}
	if err := queue(); err != nil {
		t.Fatal(err)
	}
	retry, err := rt.batches.Prepare(t.Context(), fundingOfficer(payoutBatchTestActor), "retry", PayoutBatchRequest{Claims: []string{claim.Reference}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rt.batches.Release(t.Context(), actor, "release-retry", retry.Reference); err != nil {
		t.Fatal(err)
	}
	id := retry.Instructions[0].EndToEndID
	if id == ref {
		t.Fatal("retry reused original end-to-end ID")
	}
	if _, err := outcomes.RecordOutcome(t.Context(), actor, "reject", id, PayoutOutcomeRequest{Outcome: PayoutOutcomeFailed}); err != nil {
		t.Fatal(err)
	}
	if err := queue(); err != nil {
		t.Fatalf("queue after rejected retry = %v", err)
	}
}

func TestDepositReturnClosesOnlyMatchingChallenge(t *testing.T) {
	t.Parallel()
	env, accounts := newMicroDepositReleaseEnv(t)
	packed := startPayoutMicroDeposit(t, accounts, env.account.Reference)
	ref, _, _ := strings.Cut(packed, "\x00")
	b := prepareMicroDepositBatch(t, env.payoutBatchTestEnv)
	releaseMicroDepositBatch(t, env, b.Reference)
	settleMicroDepositBatch(t, env, b.Reference, ref)
	outcomes := NewPayoutOutcomeService(PayoutStatusDeps{Store: env.store, Pack: env.pack, Clock: env.clock})
	if _, err := outcomes.RecordOutcome(t.Context(), fundingOfficer(payoutReleaseTestActor), "return", ref, PayoutOutcomeRequest{Outcome: PayoutOutcomeWrittenBack}); err != nil {
		t.Fatal(err)
	}
	fresh, _, _ := strings.Cut(startPayoutMicroDeposit(t, accounts, env.account.Reference), "\x00")
	assertMicroDepositRestart(t, env.store, ref, fresh)
}

func TestReimbursementReturnRequiresOriginalCredit(t *testing.T) {
	t.Parallel()
	rt := newOperatorReimbursementRuntime(t)
	claim := rt.validatedClaim(t, "INV-REFUSED", "100.00")
	view := rt.create(t, claim.Reference)
	actor := fundingOfficer(payoutReleaseTestActor)
	if _, err := rt.batches.Release(t.Context(), actor, "release", view.PayoutBatchReference); err != nil {
		t.Fatal(err)
	}
	consumer := NewAnswerConsumer(rt.store, rt.clock, nil)
	consumeAnswer(t.Context(), t, consumer, answerEventOne, accountingcontract.ActionInstructionRefused,
		fmt.Sprintf(`{"schema_id":"InstructionRefused","schema_version":1,"source":"urn:civiclevy:payments",
		"message":"tourist_refund_paid","reference":%q,"reason":"journal_lock_active"}`, claim.Reference))
	outcomes := NewPayoutOutcomeService(PayoutStatusDeps{Store: rt.store, Pack: rt.pack, Clock: rt.clock})
	_, err := outcomes.RecordOutcome(t.Context(), actor, "return", view.Reference, PayoutOutcomeRequest{Outcome: PayoutOutcomeFailed})
	if conflictReason(err) != domain.ReasonInvalidState {
		t.Fatalf("return after refused credit = %v", err)
	}
	if countClaimsPaid(t, rt, claim.Reference) != 1 ||
		returnedOutcomeTestCount(t, rt.store, `SELECT count(*) FROM payments.instruction WHERE message=$1`, paymentcontract.TouristReversalAction) != 0 {
		t.Fatal("return altered a claim with conflicting accounting evidence")
	}
}

func TestDirectReturnRequiresMatchingPaymentState(t *testing.T) {
	t.Parallel()
	var in payoutInstructionTransition
	claim := storedTouristClaim{State: TouristClaimStatePayoutQueued}
	payout := storedTouristPayout{State: touristPayoutStatePaid}
	for _, state := range []string{PayoutInstructionStateSent, PayoutInstructionStateSettled} {
		in.before.State = state
		if _, err := in.checkDirectReturn(t.Context(), claim, payout); conflictReason(err) != domain.ReasonInvalidState {
			t.Fatalf("%s mismatched return = %v", state, err)
		}
	}
}

func TestLateDepositFailurePreservesNewChallenge(t *testing.T) {
	t.Parallel()
	env, accounts := newMicroDepositReleaseEnv(t)
	ref, _, _ := strings.Cut(startPayoutMicroDeposit(t, accounts, env.account.Reference), "\x00")
	b := prepareMicroDepositBatch(t, env.payoutBatchTestEnv)
	releaseMicroDepositBatch(t, env, b.Reference)
	later := clock.NewFixedClock(time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC))
	fresh := payoutMicroDepositService(env.store, env.pack, later)
	next, _, _ := strings.Cut(startPayoutMicroDeposit(t, fresh, env.account.Reference), "\x00")
	outcomes := NewPayoutOutcomeService(PayoutStatusDeps{Store: env.store, Pack: env.pack, Clock: later})
	if _, err := outcomes.RecordOutcome(t.Context(), fundingOfficer(payoutReleaseTestActor), "failure", ref, PayoutOutcomeRequest{Outcome: PayoutOutcomeFailed}); err != nil {
		t.Fatal(err)
	}
	assertMicroDepositRestart(t, env.store, ref, next)
}

// Older records may have a direct instruction alongside an operator credit.
// Only the failed, unpaid attempt can be retired in this case.
func TestFailedDirectAttemptCannotReverseOperatorCredit(t *testing.T) {
	t.Parallel()
	rt := newOperatorReimbursementRuntime(t)
	claim := rt.validatedClaim(t, "INV-OVERLAP", "100.00")
	view := rt.create(t, claim.Reference)
	actor := fundingOfficer(payoutReleaseTestActor)
	if _, err := rt.batches.Release(t.Context(), actor, "release", view.PayoutBatchReference); err != nil {
		t.Fatal(err)
	}
	err := rt.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		err := insertTouristPayout(ctx, tx, storedTouristPayout{
			Claim: claim.Reference, Mode: "operator", AmountMinor: 10000,
			PayingAccount: "refunds", PayoutAccountReference: rt.account.Reference,
			State: touristPayoutStateQueued, RecordedBy: string(actor.ID), RecordedAt: rt.clock.Now(), Revision: 1,
		})
		if err != nil {
			return err
		}
		in := payoutInstructionTransition{tx: tx, at: rt.clock.Now(), before: storedPayoutInstruction{
			TouristClaimReference: claim.Reference, State: PayoutInstructionStateSent, AmountMinor: 10000,
			PayoutAccountReference: rt.account.Reference, EndToEndID: touristPayoutEndToEndID(claim.Reference),
		}}
		in.before.AmountMinor++
		if err := in.returnDirect(ctx); conflictReason(err) != domain.ReasonInvalidState {
			t.Fatalf("amount mismatch = %v", err)
		}
		in.before.AmountMinor--
		in.before.State = PayoutInstructionStateSettled
		if err := in.returnDirect(ctx); conflictReason(err) != domain.ReasonInvalidState {
			t.Fatalf("settlement without direct credit = %v", err)
		}
		in.before.State = PayoutInstructionStateSent
		return in.returnDirect(ctx)
	})
	if err != nil {
		t.Fatal(err)
	}
	if countClaimsPaid(t, rt, claim.Reference) != 1 ||
		returnedOutcomeTestCount(t, rt.store, `SELECT count(*) FROM payments.tourist_payout WHERE returned_at IS NOT NULL`) != 1 ||
		returnedOutcomeTestCount(t, rt.store, `SELECT count(*) FROM payments.instruction WHERE message=$1`, paymentcontract.TouristReversalAction) != 0 {
		t.Fatal("failed direct attempt affected the confirmed operator credit")
	}
}

func TestCancelReimbursementRequiresUnsentInstruction(t *testing.T) {
	t.Parallel()
	rt := newOperatorReimbursementRuntime(t)
	claim := rt.validatedClaim(t, "INV-CANCEL", "100.00")
	view := rt.create(t, claim.Reference)
	ref := view.PayoutBatchReference
	if _, err := rt.store.Exec(t.Context(), `UPDATE payments.payout_instruction SET state='sent' WHERE batch_reference=$1`, ref); err != nil {
		t.Fatal(err)
	}
	actor := fundingOfficer(payoutReleaseTestActor)
	if _, err := rt.batches.Cancel(t.Context(), actor, "cancel", ref); conflictReason(err) != domain.ReasonInvalidState {
		t.Fatalf("cancel with sent line = %v", err)
	}
	actor.ID = rt.operatorAct.ID
	if _, err := rt.batches.Withdraw(t.Context(), actor, "withdraw", ref); conflictReason(err) != domain.ReasonInvalidState {
		t.Fatalf("withdraw with sent line = %v", err)
	}
	if returnedOutcomeTestCount(t, rt.store, `SELECT count(*) FROM payments.operator_reimbursement_claim WHERE NOT released`) != 1 {
		t.Fatal("claim with conflicting send evidence was released")
	}
}
