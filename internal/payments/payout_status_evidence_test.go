package payments

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestSettlementContradictionStopsPendingReplacement(t *testing.T) {
	t.Parallel()
	env := newPayoutReleaseTestEnv(t)
	first := releasedBatchForStatusTest(t, env)
	loadStatusOutcome(t, env, first.Reference, payoutStatusRejectedCode, payoutResultReason)
	second := secondVerifiedPayoutAccount(t, env.payoutBatchTestEnv)
	seedPayoutBatchQueuedClaim(t, env.payoutBatchTestEnv, payoutBatchClaimSeed{
		Reference: payoutStatusTestSecond, Taxpayer: second.TaxpayerReference,
		Payout: second.Reference, AmountMinor: 50000, ResidualMinor: 30050,
	})
	actor := fundingOfficer(payoutBatchTestActor)
	next, err := env.svc.Prepare(t.Context(), actor, "prepare", PayoutBatchRequest{Claims: []string{payoutStatusTestSecond}})
	if err != nil {
		t.Fatal(err)
	}
	env.channel.failRemaining = 1
	if _, err := env.svc.Release(t.Context(), fundingOfficer(payoutReleaseTestActor), "release", next.Reference); err != nil {
		t.Fatal(err)
	}
	assertPayoutHandoffState(t, env, next.Reference, payoutHandoffStatePending, 1)
	report := payoutStatusTestXML("LATE", first.Reference, "2026-12-15T12:01:00Z", "ACSC",
		payoutStatusTestLine{endToEnd: payoutBatchTestClaimOne, status: payoutStatusSettledCode})
	result, err := statusServiceForTest(env).Load(t.Context(), actor, "contradiction", report)
	if err != nil || result.Applied || len(result.Holds) != 1 || result.Holds[0].Reason != "settlement_after_failure" {
		t.Fatalf("contradiction = %+v, %v", result, err)
	}
	if err := env.svc.RetryHandoffs(t.Context()); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("pending handoff error = %v", err)
	}
	if calls, writes, _ := env.channel.counts(); calls != 2 || writes != 1 {
		t.Fatalf("channel calls=%d writes=%d", calls, writes)
	}
	err = env.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return guardPayoutBatchClaims(ctx, tx, []string{payoutStatusTestSecond})
	})
	if conflictReason(err) != domain.ReasonRefundHoldActive {
		t.Fatalf("replacement guard = %v", err)
	}
}

func TestPayoutEvidenceUsesFrozenCurrencyAndHoldsOnlyDisputedLine(t *testing.T) {
	t.Parallel()
	env, batch := prepareReleasedTwoClaimBatch(t)
	env.pack.Payments.Payouts.FileCurrency = "USD"
	xml := payoutStatusTestXML("MIXED", batch.Reference, payoutResultCreated, payoutResultGroup,
		payoutStatusTestLine{endToEnd: payoutBatchTestClaimOne, status: payoutStatusSettledCode, amount: "12500.0", currency: "XXX"},
		payoutStatusTestLine{endToEnd: payoutStatusTestSecond, status: payoutStatusSettledCode, amount: "300.501", currency: "XXX"})
	file, err := statusServiceForTest(env).Load(t.Context(), fundingOfficer(payoutBatchTestActor), "mixed", xml)
	if err != nil || !file.Applied || len(file.Holds) != 1 || file.Holds[0].LineNumber != 2 || file.Holds[0].Reason != "invalid_amount" {
		t.Fatalf("mixed status = %+v, %v", file, err)
	}
	if returnedOutcomeTestCount(t, env.store, `SELECT count(*) FROM payments.payout_status_file
        WHERE reference=$1 AND file_bytes=$2`, file.Reference, xml) != 1 {
		t.Fatal("original bank evidence missing")
	}
	assertPayoutStatusState(t, env, batch.Reference, PayoutBatchStatePartSettled, PayoutInstructionStateSent)
	assertRefundDisbursedOutbox(t, env, 1)
}

func TestPayoutStatusConflictingLines(t *testing.T) {
	t.Parallel()
	env := newPayoutReleaseTestEnv(t)
	batch := releasedBatchForStatusTest(t, env)
	svc := statusServiceForTest(env)
	actor := fundingOfficer(payoutBatchTestActor)
	settled := payoutStatusTestLine{endToEnd: payoutBatchTestClaimOne, status: payoutStatusSettledCode}
	rejected := payoutStatusTestLine{endToEnd: payoutBatchTestClaimOne, status: payoutStatusRejectedCode}
	for _, tc := range []struct {
		group, reason string
		lines         []payoutStatusTestLine
	}{
		{"RJCT", "group_status_conflict", []payoutStatusTestLine{settled}},
		{"PART", "duplicate_end_to_end_id", []payoutStatusTestLine{settled, rejected}},
		{"ACSC", bankCurrencyMismatch, []payoutStatusTestLine{{endToEnd: payoutBatchTestClaimOne, status: payoutStatusSettledCode, currency: "USD", amount: "12500.00"}}},
		{"ACSC", bankAmountDiffers, []payoutStatusTestLine{{endToEnd: payoutBatchTestClaimOne, status: payoutStatusSettledCode, currency: "XXX", amount: "1.00"}}},
	} {
		xml := payoutStatusTestXML(tc.reason, batch.Reference, payoutResultCreated, tc.group, tc.lines...)
		file, err := svc.Load(t.Context(), actor, tc.reason, xml)
		if err != nil || file.Applied || len(file.Holds) != len(tc.lines) || file.Holds[0].Reason != tc.reason {
			t.Fatalf("%s = %+v, %v", tc.reason, file, err)
		}
	}
	assertRefundDisbursedOutbox(t, env, 0)
	loadStatusOutcome(t, env, batch.Reference, payoutStatusSettledCode, "")
	xml := payoutStatusTestXML("reverse", batch.Reference, payoutResultCreated, "RJCT", rejected)
	file, err := svc.Load(t.Context(), actor, "reverse", xml)
	if err != nil || len(file.Holds) != 1 || file.Holds[0].Reason != "rejection_after_settlement" {
		t.Fatalf("rejection = %+v, %v", file, err)
	}
	assertRefundDisbursedOutbox(t, env, 1)
}
