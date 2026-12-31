package payments

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const reducedTestAmount = "600.00"

func TestReducedAmountUsesClaimScaleAndFloor(t *testing.T) {
	t.Parallel()
	pack := approvalTestPack(t)
	c := RefundClaim{TaxType: "vat", Currency: pack.Currency, fractionalDigits: 2, amountMinor: 1000_00}
	for _, input := range []string{"", "bad", "0", "-1", "9.99", "600.001", "1000", "1000.01"} {
		_, err := c.reducedAmount(pack, input)
		var invalid *payoutValidationError
		if !errors.As(err, &invalid) || len(invalid.Issues) != 1 || invalid.Issues[0].Pointer != refundAmountPointer ||
			invalid.Issues[0].Reason != string(domain.ReasonReducedAmountInvalid) {
			t.Errorf("amount %q = %v", input, err)
		}
	}
	for input, want := range map[string]string{"10": "10.00", "600.0": reducedTestAmount, "999.99": "999.99"} {
		if amount, err := c.reducedAmount(pack, input); err != nil || amount.String() != want {
			t.Errorf("amount %q = %s, %v", input, amount.String(), err)
		}
	}
	c.fractionalDigits++
	if _, err := c.reducedAmount(pack, reducedTestAmount); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("changed currency scale = %v", err)
	}
}

func TestReductionRefusalRestoresVoteAndRetrySurvivesRedelivery(t *testing.T) {
	t.Parallel()
	rt := newRefundApprovalRuntime(t, refundBandedTestAmount, false)
	claim := rt.reserve(t, rt.open(t, payoutOwner(), refundBandedTestAmount))
	rt.recommend(t, refundOfficer("officer"), claim.Reference, refundRecommendationWhy)
	voter := refundApprover("first")
	assertPayoutHTTPProblem(t, rt.handler, voter, payoutHTTPProblemCase{
		method: http.MethodPost, path: refundApprovalRoute(claim.Reference, "decision"),
		body:   `{"decision":"reduce","rationale":"No amount."}`,
		status: http.StatusUnprocessableEntity, reason: string(domain.ReasonReducedAmountInvalid),
	})
	req := RefundDecisionRequest{Decision: RefundDecisionReduce, Rationale: refundApprovalReason, Amount: reducedTestAmount}
	first := rt.decide(t, voter, claim.Reference, req)
	if first.State != RefundClaimStateReducing || first.Amount != claim.Amount {
		t.Fatalf("unconfirmed reduction = %+v", first)
	}
	assertPayoutHTTPProblem(t, rt.handler, voter, payoutHTTPProblemCase{
		method: http.MethodPost, path: refundApprovalRoute(claim.Reference, "decision"),
		body: `{"decision":"approve","rationale":"in flight"}`, status: http.StatusConflict, reason: string(domain.ReasonInvalidState),
	})
	refusal := reductionRefusal(claim)
	consumeRefundReply(t, rt, refusal)
	pending := rt.readClaim(t, payoutOwner(), claim.Reference)
	if pending.State != refundPendingApproval || pending.Amount != claim.Amount || pending.NextRole != RoleRefundApprover ||
		pending.RefusalReason != "reservation_unknown" {
		t.Fatalf("refused = %+v", pending)
	}
	retry := rt.decide(t, voter, claim.Reference, req)
	consumeRefundReply(t, rt, refusal)
	consumeRefundReply(t, rt, reservedTestEvent(claim, claim.Amount))
	wrong := reservedTestEvent(claim, "500.00")
	if err := rt.consumer.Consume(t.Context(), wrong); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("mismatched reservation = %v", err)
	}
	assertReductionPending(t, rt, retry)
	confirmBandedReduction(t, rt, claim, retry.Revision)
}

func reservedTestEvent(c RefundClaim, amount string) delivery.Event {
	event := answerTestEvent(RefundReservedAction, "reserved-"+amount, fmt.Sprintf(
		`{"schema_id":"RefundReserved","schema_version":1,"refund_reference":%q,"account_reference":%q,"amount":%q}`,
		c.Reference, c.AccountReference, amount))
	event.Subject = c.Reference
	return event
}

func consumeRefundReply(t *testing.T, rt *refundApprovalRuntime, event delivery.Event) {
	t.Helper()
	if err := rt.consumer.Consume(t.Context(), event); err != nil {
		t.Fatal(err)
	}
}

func assertReductionPending(t *testing.T, rt *refundApprovalRuntime, claim RefundClaim) {
	t.Helper()
	got := rt.readClaim(t, payoutOwner(), claim.Reference)
	if got.State != RefundClaimStateReducing || got.Amount != claim.Amount || got.Revision != claim.Revision {
		t.Fatalf("pending reduction = %+v", got)
	}
	var reservations, events int
	err := rt.store.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM payments.refund_reservation WHERE claim_reference=$1),
		(SELECT count(*) FROM payments.outbox WHERE subject=$1 AND event_type IN ($2,$3))`,
		claim.Reference, RefundClaimDecidedType, paymentsEventType(instructionRefundApproved)).Scan(&reservations, &events)
	if err != nil || reservations != 1 || events != 0 {
		t.Fatalf("before confirmation reservations=%d events=%d, %v", reservations, events, err)
	}
}

func confirmBandedReduction(t *testing.T, rt *refundApprovalRuntime, claim RefundClaim, revision int) {
	t.Helper()
	reply := reservedTestEvent(claim, reducedTestAmount)
	consumeRefundReply(t, rt, reply)
	consumeRefundReply(t, rt, reply)
	next := rt.readClaim(t, payoutOwner(), claim.Reference)
	if next.State != refundPendingApproval || next.NextRole != "supervisor" || next.Amount != reducedTestAmount ||
		next.Revision != revision+1 || next.RefusalReason != "" {
		t.Fatalf("after first level = %+v", next)
	}
	var count int
	err := rt.store.QueryRow(t.Context(), `SELECT count(*) FROM payments.refund_reservation r
		JOIN payments.refund_claim_decision d USING (claim_reference,instruction_id,amount_minor)
		WHERE r.claim_reference=$1 AND r.amount_minor=60000 AND d.decision='reduce' AND d.rationale=$2`,
		claim.Reference, refundApprovalReason).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("confirmed reductions = %d, %v", count, err)
	}
	assertPayoutHTTPProblem(t, rt.handler, refundApprover("first"), payoutHTTPProblemCase{
		method: http.MethodPost, path: refundApprovalRoute(claim.Reference, "decision"),
		body: `{"decision":"approve","rationale":"repeat"}`, status: http.StatusConflict, reason: string(domain.ReasonAlreadyVoted),
	})
	last := rt.decide(t, refundSupervisor("second"), claim.Reference, RefundDecisionRequest{
		Decision: RefundDecisionReduce, Rationale: "Reconciled again.", Amount: "400.00",
	})
	consumeRefundReply(t, rt, reply)
	consumeRefundReply(t, rt, reservedTestEvent(claim, "400.00"))
	final := rt.readClaim(t, payoutOwner(), claim.Reference)
	if final.State != refundApproved || final.Revision != last.Revision+1 || final.Amount != "400.00" {
		t.Fatalf("final decision = %+v", final)
	}
	assertRefundApprovalClosed(t, rt, claim.Reference)
}

func TestReductionRefusesHeldCredit(t *testing.T) {
	t.Parallel()
	rt := newRefundApprovalRuntime(t, refundApprovalTestAmount, true)
	claim := rt.open(t, payoutOwner(), refundApprovalTestAmount)
	assertPayoutHTTPProblem(t, rt.handler, refundApprover("first"), payoutHTTPProblemCase{
		method: http.MethodPost, path: refundApprovalRoute(claim.Reference, "decision"),
		body:   `{"decision":"reduce","amount":"10","rationale":"Held."}`,
		status: http.StatusConflict, reason: string(domain.ReasonRefundHoldActive),
	})
}

func TestReductionRejectsUnrelatedOrIncompleteAnswers(t *testing.T) {
	t.Parallel()
	c := RefundClaim{State: RefundClaimStateReducing, Reference: "RFC-1", AccountReference: refundTestAccount,
		Currency: "XXX", fractionalDigits: 2, amountMinor: 1000_00}
	if err := c.CheckDecision(); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("vote while reducing = %v", err)
	}
	for _, tc := range []struct {
		claim, account, amount string
		want                   error
	}{
		{"other", refundTestAccount, reducedTestAmount, domain.ErrConflict},
		{c.Reference, "other", reducedTestAmount, domain.ErrMalformedPayload},
		{c.Reference, refundTestAccount, "", domain.ErrMalformedPayload},
	} {
		_, err := c.transitionReduction(InstructionAnswer{Reference: tc.claim, AccountReference: tc.account,
			Outcome: InstructionStateAnswered, Amount: tc.amount}, 600_00)
		if !errors.Is(err, tc.want) {
			t.Errorf("reply %+v = %v", tc, err)
		}
	}
}

func TestReductionRollsBackWhenApprovalCannotBeSent(t *testing.T) {
	t.Parallel()
	rt := newRefundApprovalRuntime(t, refundApprovalTestAmount, false)
	claim := rt.reserve(t, rt.open(t, payoutOwner(), refundApprovalTestAmount))
	rt.recommend(t, refundOfficer("officer"), claim.Reference, refundRecommendationWhy)
	pending := rt.decide(t, refundApprover("first"), claim.Reference, RefundDecisionRequest{
		Decision: RefundDecisionReduce, Amount: "80.00", Rationale: refundApprovalReason,
	})
	// A conflicting approval instruction must roll back the reservation and the vote.
	err := rt.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return appendRefundApprovedInstruction(ctx, tx, claim, rt.clock.Now())
	})
	if err != nil {
		t.Fatal(err)
	}
	err = rt.consumer.Consume(t.Context(), reservedTestEvent(claim, "80.00"))
	if !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("approval conflict = %v", err)
	}
	read := rt.readClaim(t, payoutOwner(), claim.Reference)
	if read.State != RefundClaimStateReducing || read.Revision != pending.Revision || read.Amount != claim.Amount {
		t.Fatalf("claim after rollback = %+v", read)
	}
	var state string
	var count int
	err = rt.store.QueryRow(t.Context(), `SELECT i.state,
		(SELECT count(*) FROM payments.refund_reservation r WHERE r.instruction_id=i.id)
		FROM payments.instruction i WHERE i.message=$1`, reservationReduced).Scan(&state, &count)
	if err != nil || state != InstructionStateSent || count != 0 {
		t.Fatalf("instruction after rollback = %s, reservations=%d, %v", state, count, err)
	}
}

func reductionRefusal(claim RefundClaim) delivery.Event {
	refusal := answerTestEvent(accountingcontract.ActionInstructionRefused, "reduction-refused",
		fmt.Sprintf(`{"schema_id":"InstructionRefused","schema_version":1,"source":%q,"message":%q,"reference":%q,"reason":"reservation_unknown"}`,
			Source, reservationReduced, claim.Reference))
	refusal.Subject = claim.Reference
	return refusal
}

func TestApproveOriginalAmountAfterReductionRefusal(t *testing.T) {
	t.Parallel()
	rt := newRefundApprovalRuntime(t, refundApprovalTestAmount, false)
	claim := rt.reserve(t, rt.open(t, payoutOwner(), refundApprovalTestAmount))
	rt.recommend(t, refundOfficer("officer"), claim.Reference, refundRecommendationWhy)
	voter := refundApprover("first")
	rt.decide(t, voter, claim.Reference, RefundDecisionRequest{
		Decision: RefundDecisionReduce, Amount: "80.00", Rationale: refundApprovalReason,
	})
	consumeRefundReply(t, rt, reductionRefusal(claim))
	got := rt.decide(t, voter, claim.Reference, RefundDecisionRequest{
		Decision: RefundDecisionApprove, Rationale: "Confirmed the original amount.",
	})
	if got.State != refundApproved || got.Amount != claim.Amount || got.RefusalReason != "" {
		t.Fatalf("approval after refusal = %+v", got)
	}
}
