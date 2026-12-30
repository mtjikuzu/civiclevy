package payments

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func (s refundClaims) reduceRefundClaim(ctx context.Context, tx pgx.Tx, state refundDecisionState, input string) (RefundClaim, error) {
	amount, err := state.claim.reducedAmount(s.pack, input)
	if err != nil {
		return RefundClaim{}, err
	}
	if state.claim.CreditReference != "" {
		return RefundClaim{}, domain.NewConflict(domain.ReasonInvalidState, refundStatePointer, "A held credit has no reservation to reduce.")
	}
	next := state.claim
	next.State, next.RefusalReason, next.Revision = RefundClaimStateReducing, "", next.Revision+1
	instruction, err := AppendInstruction(ctx, tx, state.now, next.reduction(amount))
	if err != nil {
		return RefundClaim{}, err
	}
	record := refundDecisionRecord{ClaimReference: next.Reference, ApprovalID: state.approval.ID,
		Actor: state.actor.ID, Role: state.role, Decision: state.decision, Rationale: state.rationale,
		DecidedAt: state.now, AmountMinor: amount.MinorUnits(), InstructionID: instruction.ID}
	if err := insertRefundDecision(ctx, tx, record); err != nil {
		return RefundClaim{}, err
	}
	if err := updateRefundClaim(ctx, tx, next); err != nil {
		return RefundClaim{}, err
	}
	err = s.writeDecisionHistory(ctx, tx, decisionChange{
		before: state.claim, after: next, actor: state.actor, rationale: state.rationale,
		action: "refund_claim_reducing", now: state.now,
	})
	return next, err
}

func (s refundClaims) answerReduction(ctx context.Context, tx pgx.Tx, a InstructionAnswer) error {
	before, err := lockRefundClaim(ctx, tx, a.Reference)
	if err != nil {
		return err
	}
	reduction, err := loadReduction(ctx, tx, a)
	if err != nil {
		return err
	}
	after, err := before.transitionReduction(a, reduction.minor)
	if err != nil {
		return err
	}
	if a.Outcome == InstructionStateRefused {
		if err := recordApprovalRefusal(ctx, tx, after, a); err != nil {
			return err
		}
	} else if err := s.confirmReduction(ctx, tx, &after, reduction, a.instructionID); err != nil {
		return err
	}
	return s.saveAnswer(ctx, tx, a, before, after)
}

func (s refundClaims) confirmReduction(ctx context.Context, tx pgx.Tx, claim *RefundClaim, reduction refundReduction, id int64) error {
	if err := recordReservation(ctx, tx, *claim, id); err != nil {
		return err
	}
	progress, err := s.approvalProgressFor(ctx, tx, claim.Reference)
	if err != nil {
		return err
	}
	if !progress.Complete && progress.NextRole == "" {
		return domain.ErrConflict
	}
	now := s.clock.Now().UTC().Truncate(time.Microsecond)
	if _, err := applyRefundVote(ctx, tx, claim, reduction.reviewID, progress, now); err != nil {
		return err
	}
	return appendRefundDecidedEvent(ctx, tx, decisionChange{
		after: *claim, decision: RefundDecisionReduce, rationale: reduction.rationale, progress: progress, now: now,
	})
}
