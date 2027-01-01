package payments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/approval"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const refundDecisionVoteKey = "refund_claim_decision_vote_key"

type refundDecisionState struct {
	claim     RefundClaim
	approval  Approval
	pin       pinnedApproval
	actor     auth.Principal
	decision  string
	rationale string
	decisions []refundClaimDecision
	role      string
	now       time.Time
}

func (s refundClaims) ready() error {
	if s.db == nil || s.pack == nil || s.clock == nil || s.writer == nil {
		return domain.ErrUnavailable
	}
	return nil
}

func refundOfficerRole(pack *countrypack.Pack, actor auth.Principal) string {
	if pack == nil {
		return ""
	}
	for _, role := range pack.Permissions[PermissionMakeRefundDecision] {
		if actor.HasRole(auth.Role(role)) {
			return role
		}
	}
	return ""
}

func (s refundClaims) recommend(ctx context.Context, actor auth.Principal, reference string,
	req RefundRecommendationRequest,
) (RefundClaim, error) {
	if err := s.ready(); err != nil {
		return RefundClaim{}, err
	}
	rationale, err := validateRefundRecommendationRequest(req)
	if err != nil {
		return RefundClaim{}, err
	}
	if !s.officer(actor) {
		return RefundClaim{}, domain.NewForbidden(domain.ReasonRoleMissing, refundRolesPointer, refundRolesDetail)
	}
	var out RefundClaim
	err = s.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		result, err := s.recommendTx(ctx, tx, actor, refundOfficerRole(s.pack, actor), reference, rationale)
		if err != nil {
			return err
		}
		out = result
		return nil
	})
	return out, err
}

func (s refundClaims) recommendTx(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	role, reference, rationale string,
) (RefundClaim, error) {
	claim, err := lockRefundClaim(ctx, tx, reference)
	if err != nil {
		return RefundClaim{}, err
	}
	if claim.State != refundReserved && claim.State != refundPendingApproval {
		return RefundClaim{}, domain.NewConflict(domain.ReasonInvalidState,
			refundStatePointer, refundStateRecommendDetail)
	}
	now := s.clock.Now().UTC().Truncate(time.Microsecond)
	review, pin, err := s.openRefundApproval(ctx, tx, actor.ID, claim, now)
	if err != nil {
		return RefundClaim{}, err
	}
	record := refundDecisionRecord{ClaimReference: claim.Reference, ApprovalID: review.ID,
		Actor: actor.ID, Role: role, Decision: refundDecisionRecommend,
		Rationale: rationale, DecidedAt: now}
	if err := refundDecisionInsertError(insertRefundDecision(ctx, tx, record)); err != nil {
		return RefundClaim{}, err
	}
	next := claim
	next.State, next.Revision = refundPendingApproval, claim.Revision+1
	next.RefusalReason = ""
	if err := updateRefundClaim(ctx, tx, next); err != nil {
		return RefundClaim{}, err
	}
	progress, err := refundApprovalProgress(refundApprovalReview(review, pin), nil)
	if err != nil {
		return RefundClaim{}, approvalInvalidVotesError()
	}
	applyRefundApprovalProgress(&next, progress)
	if err := s.writeDecisionHistory(ctx, tx, decisionChange{
		before: claim, after: next, actor: actor, rationale: rationale,
		action: refundClaimRecommendedAction, now: now,
	}); err != nil {
		return RefundClaim{}, err
	}
	return next, nil
}

func (s refundClaims) openRefundApproval(ctx context.Context, tx pgx.Tx, maker domain.PrincipalID,
	claim RefundClaim, at time.Time,
) (Approval, pinnedApproval, error) {
	review, pin, err := lockApprovalByTarget(ctx, tx, refundApprovalKind, claim.Reference)
	switch {
	case errors.Is(err, domain.ErrNotFound):
		return s.insertRefundApproval(ctx, tx, OpenReview{
			TargetKind: refundApprovalKind, TargetReference: claim.Reference,
			Maker: maker, Amount: claim.Amount,
		}, at)
	case err != nil:
		return Approval{}, pinnedApproval{}, err
	case review.State == ApprovalOpen:
		return Approval{}, pinnedApproval{}, domain.NewConflict(domain.ReasonInvalidState,
			approvalPointer, refundReviewAlreadyOpenDetail)
	default:
		if err := reopenApproval(ctx, tx, review.ID, maker); err != nil {
			return Approval{}, pinnedApproval{}, err
		}
		review.State, review.ClosedAt, review.Maker = ApprovalOpen, nil, maker
		return review, pin, nil
	}
}

func (s refundClaims) insertRefundApproval(ctx context.Context, tx pgx.Tx, target OpenReview,
	at time.Time,
) (Approval, pinnedApproval, error) {
	pin, err := pinApprovalReview(s.pack, target)
	if err != nil {
		return Approval{}, pinnedApproval{}, err
	}
	raw, err := json.Marshal(pin)
	if err != nil {
		return Approval{}, pinnedApproval{}, fmt.Errorf("refund approval schedule: %w", err)
	}
	review, err := insertApproval(ctx, tx, target, raw, at)
	if err != nil {
		return Approval{}, pinnedApproval{}, approvalInsertError(err)
	}
	return review, pin, nil
}

func (s refundClaims) decide(ctx context.Context, actor auth.Principal, reference string,
	req RefundDecisionRequest,
) (RefundClaim, error) {
	if err := s.ready(); err != nil {
		return RefundClaim{}, err
	}
	var err error
	req.Decision, req.Rationale, err = validateRefundDecisionRequest(req)
	if err != nil {
		return RefundClaim{}, err
	}
	var out RefundClaim
	err = s.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		result, err := s.decideTx(ctx, tx, actor, reference, req)
		if err != nil {
			return err
		}
		out = result
		return nil
	})
	return out, err
}

func (s refundClaims) decideTx(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	reference string, req RefundDecisionRequest,
) (RefundClaim, error) {
	claim, err := lockRefundClaim(ctx, tx, reference)
	if err != nil {
		return RefundClaim{}, err
	}
	if err := claim.CheckDecision(); err != nil {
		return RefundClaim{}, err
	}
	if claim.State != refundPendingApproval {
		return RefundClaim{}, domain.NewConflict(domain.ReasonInvalidState,
			refundStatePointer, refundStateDecisionDetail)
	}
	review, pin, err := lockApprovalByTarget(ctx, tx, refundApprovalKind, claim.Reference)
	if errors.Is(err, domain.ErrNotFound) {
		return RefundClaim{}, domain.NewConflict(domain.ReasonInvalidState,
			approvalPointer, refundReviewClosedDetail)
	}
	if err != nil {
		return RefundClaim{}, err
	}
	if review.State != ApprovalOpen {
		return RefundClaim{}, domain.NewConflict(domain.ReasonInvalidState,
			approvalPointer, refundReviewClosedDetail)
	}
	state, err := s.prepareDecision(ctx, tx, refundDecisionState{
		claim: claim, approval: review, pin: pin,
		actor: actor, decision: req.Decision, rationale: req.Rationale,
	})
	if err != nil {
		return RefundClaim{}, err
	}
	switch req.Decision {
	case RefundDecisionReduce:
		return s.reduceRefundClaim(ctx, tx, state, req.Amount)
	case RefundDecisionApprove:
		return s.approveRefundClaim(ctx, tx, state)
	case RefundDecisionReject:
		return s.rejectRefundClaim(ctx, tx, state)
	default:
		return s.returnRefundClaim(ctx, tx, state)
	}
}

func (s refundClaims) prepareDecision(ctx context.Context, tx pgx.Tx,
	state refundDecisionState,
) (refundDecisionState, error) {
	if state.actor.ID == state.approval.Maker {
		return state, domain.NewForbidden(domain.ReasonMakerIsApprover,
			approvalPointer, refundDecisionMakerDetail)
	}
	decisions, err := loadRefundDecisions(ctx, tx, state.approval.ID)
	if err != nil {
		return state, err
	}
	if refundActorVoted(decisions, state.actor.ID) {
		return state, domain.NewConflict(domain.ReasonAlreadyVoted,
			approvalPointer, approvalAlreadyVoted)
	}
	progress, err := refundApprovalProgress(refundApprovalReview(state.approval, state.pin), decisions)
	if err != nil || progress.Complete {
		return state, approvalInvalidVotesError()
	}
	if !state.actor.HasRole(auth.Role(progress.NextRole)) {
		return state, domain.NewForbidden(domain.ReasonRoleNotInBand,
			approvalRolesPointer, refundDecisionRoleDetail)
	}
	state.decisions, state.role = decisions, progress.NextRole
	state.now = s.clock.Now().UTC().Truncate(time.Microsecond)
	return state, nil
}

func (s refundClaims) approveRefundClaim(ctx context.Context, tx pgx.Tx,
	state refundDecisionState,
) (RefundClaim, error) {
	if err := s.insertDecision(ctx, tx, state, RefundDecisionApprove); err != nil {
		return RefundClaim{}, err
	}
	nextProgress, err := refundApprovalProgress(refundApprovalReview(state.approval, state.pin),
		append(append([]refundClaimDecision(nil), state.decisions...),
			refundClaimDecision{Decision: RefundDecisionApprove, Actor: state.actor.ID, Role: state.role}))
	if err != nil {
		return RefundClaim{}, approvalInvalidVotesError()
	}
	next := state.claim
	action, err := applyRefundVote(ctx, tx, &next, state.approval.ID, nextProgress, state.now)
	if err != nil {
		return RefundClaim{}, err
	}
	return s.finishDecision(ctx, tx, state, next, nextProgress, action)
}

func applyRefundVote(ctx context.Context, tx pgx.Tx, claim *RefundClaim, reviewID int64,
	progress approval.Progress, at time.Time,
) (string, error) {
	if !progress.Complete {
		return refundClaimVotedAction, nil
	}
	if err := closeApproval(ctx, tx, reviewID, at); err != nil {
		return "", err
	}
	claim.State = refundApproved
	return refundClaimApprovedAction, appendRefundApprovedInstruction(ctx, tx, *claim, at)
}

func (s refundClaims) rejectRefundClaim(ctx context.Context, tx pgx.Tx,
	state refundDecisionState,
) (RefundClaim, error) {
	if err := s.insertDecision(ctx, tx, state, RefundDecisionReject); err != nil {
		return RefundClaim{}, err
	}
	if err := closeApproval(ctx, tx, state.approval.ID, state.now); err != nil {
		return RefundClaim{}, err
	}
	heldCredit := state.claim.CreditReference
	closed, _, err := state.claim.close(refundDecisionReject)
	if err != nil {
		return RefundClaim{}, err
	}
	closed.cancellationPending = heldCredit == ""
	if heldCredit != "" {
		if err := releaseVerification(ctx, tx, heldCredit, state.now); err != nil {
			return RefundClaim{}, err
		}
	} else if err := sendRefundCancellation(ctx, tx, state.claim.Reference, state.now); err != nil {
		return RefundClaim{}, err
	}
	next := closed
	next.Revision = state.claim.Revision
	return s.finishDecision(ctx, tx, state, next, approval.Progress{Complete: true},
		refundClaimRejectedAction)
}

func (s refundClaims) returnRefundClaim(ctx context.Context, tx pgx.Tx,
	state refundDecisionState,
) (RefundClaim, error) {
	if err := s.insertDecision(ctx, tx, state, RefundDecisionReturnForInformation); err != nil {
		return RefundClaim{}, err
	}
	if err := closeApproval(ctx, tx, state.approval.ID, state.now); err != nil {
		return RefundClaim{}, err
	}
	riskLane, err := refundClaimRiskLane(ctx, tx, state.claim.Reference)
	if err != nil {
		return RefundClaim{}, err
	}
	next := state.claim
	next.State = refundReturnState(state.claim, riskLane)
	return s.finishDecision(ctx, tx, state, next, approval.Progress{Complete: true},
		refundClaimReturnedAction)
}

func refundClaimRiskLane(ctx context.Context, tx pgx.Tx, reference string) (string, error) {
	score, err := loadRefundRiskScore(ctx, tx, reference)
	if errors.Is(err, domain.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return score.Lane, nil
}

func (s refundClaims) insertDecision(ctx context.Context, tx pgx.Tx,
	state refundDecisionState, decision string,
) error {
	record := refundDecisionRecord{ClaimReference: state.claim.Reference, ApprovalID: state.approval.ID,
		Actor: state.actor.ID, Role: state.role, Decision: decision,
		Rationale: state.rationale, DecidedAt: state.now}
	return refundDecisionInsertError(insertRefundDecision(ctx, tx, record))
}

type decisionChange struct {
	before    RefundClaim
	after     RefundClaim
	actor     auth.Principal
	rationale string
	action    string
	progress  approval.Progress
	decision  string
	now       time.Time
}

func (s refundClaims) finishDecision(ctx context.Context, tx pgx.Tx, state refundDecisionState,
	next RefundClaim, progress approval.Progress, action string,
) (RefundClaim, error) {
	next.Revision = state.claim.Revision + 1
	next.RefusalReason = ""
	if err := updateRefundClaim(ctx, tx, next); err != nil {
		return RefundClaim{}, err
	}
	applyRefundApprovalProgress(&next, progress)
	change := decisionChange{before: state.claim, after: next, actor: state.actor,
		rationale: state.rationale, action: action, progress: progress,
		decision: state.decision, now: state.now}
	if err := appendRefundDecidedEvent(ctx, tx, change); err != nil {
		return RefundClaim{}, err
	}
	if err := s.writeDecisionHistory(ctx, tx, change); err != nil {
		return RefundClaim{}, err
	}
	return next, nil
}

func (s refundClaims) writeDecisionHistory(ctx context.Context, tx pgx.Tx, change decisionChange) error {
	return WriteHistory(ctx, tx, s.writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: change.after.Reference, TargetKind: refundClaimKind,
			TargetRevision: change.after.Revision, PreviousRevision: change.before.Revision,
			PreviousState: change.before.State, NextState: change.after.State,
			TaxpayerReference: change.after.TaxpayerReference, Action: change.action,
			Actor: change.actor.ID, Channel: channelForPaymentActor(change.actor),
			CorrelationReference: api.RequestID(ctx), Reason: change.rationale,
			ChangedFields: refundDecisionChangedFields(change.before.State, change.after.State),
		}, Before: change.before, After: change.after,
	})
}

func refundDecisionChangedFields(before, after string) []string {
	if before == after {
		return []string{refundDecisionChangedFieldName}
	}
	return []string{instructionStateField, refundDecisionChangedFieldName}
}

func appendRefundDecidedEvent(ctx context.Context, tx pgx.Tx, change decisionChange) error {
	payload := refundDecidedPayload(change.after, change.decision, change.rationale, change.progress)
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return appendPaymentEvent(ctx, tx, Event{
		ID: RefundClaimDecidedAction + ":" + change.after.Reference + ":" +
			strconv.Itoa(change.after.Revision),
		Type: RefundClaimDecidedType, Subject: change.after.Reference,
		Time: change.now, Data: data,
	}, change.after.Revision)
}

func appendRefundApprovedInstruction(ctx context.Context, tx pgx.Tx, claim RefundClaim, at time.Time) error {
	payload := &paymentcontract.RefundAmount{
		Refund: paymentcontract.Refund{RefundReference: claim.Reference}, Amount: claim.Amount,
	}
	*payload.Marker() = domain.VersionOne(schemaRefundApprovedID)
	key, err := approvalInstructionKey(ctx, tx, claim.Reference, "")
	if err != nil {
		return err
	}
	_, err = AppendInstruction(ctx, tx, at, InstructionRequest{
		Message: instructionRefundApproved, Reference: key, Payload: payload,
	})
	return err
}

func refundDecisionInsertError(err error) error {
	if err == nil {
		return nil
	}
	if isUniqueViolation(err, refundDecisionVoteKey) {
		return approvalAlreadyVotedError()
	}
	return err
}

func insertRefundDecision(ctx context.Context, tx pgx.Tx, record refundDecisionRecord) error {
	_, err := tx.Exec(ctx, `INSERT INTO payments.refund_claim_decision
		(claim_reference, approval_id, actor, role, decision, rationale, decided_at, amount_minor, instruction_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, NULLIF($8::bigint,0), NULLIF($9::bigint,0))`,
		record.ClaimReference, record.ApprovalID, record.Actor, record.Role,
		record.Decision, record.Rationale, record.DecidedAt, record.AmountMinor, record.InstructionID)
	return err
}

// Refused reductions remain in the audit trail but do not consume a vote.
func loadRefundDecisions(ctx context.Context, tx pgx.Tx, approvalID int64) ([]refundClaimDecision, error) {
	rows, err := tx.Query(ctx, `SELECT d.decision, d.actor, d.role
		FROM payments.refund_claim_decision d LEFT JOIN payments.instruction i ON i.id=d.instruction_id
		WHERE d.approval_id=$1 AND (d.instruction_id IS NULL OR i.state='answered') ORDER BY d.id`, approvalID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var decisions []refundClaimDecision
	for rows.Next() {
		var decision refundClaimDecision
		if err := rows.Scan(&decision.Decision, &decision.Actor, &decision.Role); err != nil {
			return nil, err
		}
		decisions = append(decisions, decision)
	}
	return decisions, rows.Err()
}

func (s refundClaims) approvalProgressFor(ctx context.Context, tx pgx.Tx,
	reference string,
) (approval.Progress, error) {
	review, pin, err := loadApprovalByTarget(ctx, tx, refundApprovalKind, reference)
	if errors.Is(err, domain.ErrNotFound) {
		return approval.Progress{}, nil
	}
	if err != nil {
		return approval.Progress{}, err
	}
	decisions, err := loadRefundDecisions(ctx, tx, review.ID)
	if err != nil {
		return approval.Progress{}, err
	}
	progress, err := refundApprovalProgress(refundApprovalReview(review, pin), decisions)
	if err != nil {
		return approval.Progress{}, approvalInvalidVotesError()
	}
	return progress, nil
}
