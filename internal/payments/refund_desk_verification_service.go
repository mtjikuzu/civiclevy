package payments

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type storedRefundLaneOverride struct {
	ID             int64
	ClaimReference string
	FromLane       string
	ToLane         string
	Score          int
	Rationale      string
	RequestedBy    domain.PrincipalID
	ConfirmedBy    domain.PrincipalID
	State          string
	RequestedAt    time.Time
	ConfirmedAt    *time.Time
}

const refundLaneOverrideColumns = `id, claim_reference, from_lane, to_lane, score,
	rationale, requested_by, confirmed_by, state, requested_at, confirmed_at`

func scanRefundLaneOverride(row pgx.Row) (storedRefundLaneOverride, error) {
	var override storedRefundLaneOverride
	err := row.Scan(&override.ID, &override.ClaimReference, &override.FromLane,
		&override.ToLane, &override.Score, &override.Rationale, &override.RequestedBy,
		&override.ConfirmedBy, &override.State, &override.RequestedAt, &override.ConfirmedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return storedRefundLaneOverride{}, domain.ErrNotFound
	}
	if err != nil {
		return storedRefundLaneOverride{}, err
	}
	override.RequestedAt = override.RequestedAt.UTC()
	if override.ConfirmedAt != nil {
		at := override.ConfirmedAt.UTC()
		override.ConfirmedAt = &at
	}
	return override, nil
}

func (r storedRefundLaneOverride) view() RefundLaneOverride {
	var confirmedAt *time.Time
	if r.ConfirmedAt != nil {
		at := r.ConfirmedAt.UTC()
		confirmedAt = &at
	}
	return RefundLaneOverride{
		ClaimReference: r.ClaimReference, FromLane: r.FromLane, ToLane: r.ToLane,
		Score: r.Score, Rationale: r.Rationale, RequestedBy: r.RequestedBy,
		ConfirmedBy: r.ConfirmedBy, State: r.State, RequestedAt: r.RequestedAt.UTC(),
		ConfirmedAt: confirmedAt,
	}
}

func loadPendingRefundLaneOverride(ctx context.Context, tx pgx.Tx,
	claimReference string,
) (storedRefundLaneOverride, bool, error) {
	override, err := scanRefundLaneOverride(tx.QueryRow(ctx, `SELECT `+
		refundLaneOverrideColumns+` FROM payments.refund_lane_override
		WHERE claim_reference=$1 AND state='pending' FOR UPDATE`, claimReference))
	if errors.Is(err, domain.ErrNotFound) {
		return storedRefundLaneOverride{}, false, nil
	}
	if err != nil {
		return storedRefundLaneOverride{}, false, err
	}
	return override, true, nil
}

func insertRefundLaneOverride(ctx context.Context, tx pgx.Tx,
	override storedRefundLaneOverride, packVersion string,
) (storedRefundLaneOverride, error) {
	return scanRefundLaneOverride(tx.QueryRow(ctx, `INSERT INTO payments.refund_lane_override
		(claim_reference, from_lane, to_lane, score, rationale, requested_by,
		 requested_at, state, pack_version)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		RETURNING `+refundLaneOverrideColumns,
		override.ClaimReference, override.FromLane, override.ToLane, override.Score,
		override.Rationale, override.RequestedBy, override.RequestedAt,
		override.State, packVersion))
}

func confirmRefundLaneOverride(ctx context.Context, tx pgx.Tx, id int64,
	actor domain.PrincipalID, at time.Time,
) (storedRefundLaneOverride, error) {
	return scanRefundLaneOverride(tx.QueryRow(ctx, `UPDATE payments.refund_lane_override
		SET state='confirmed', confirmed_by=$2, confirmed_at=$3
		WHERE id=$1 AND state='pending'
		RETURNING `+refundLaneOverrideColumns, id, actor, at))
}

func effectiveRefundLane(ctx context.Context, tx pgx.Tx, claimReference string,
	score RefundRiskScore,
) (string, error) {
	var lane string
	err := tx.QueryRow(ctx, `SELECT to_lane FROM payments.refund_lane_override
		WHERE claim_reference=$1 AND state='confirmed' ORDER BY id DESC LIMIT 1`,
		claimReference).Scan(&lane)
	if errors.Is(err, pgx.ErrNoRows) {
		return score.Lane, nil
	}
	return lane, err
}

type verificationOutcomeRow struct {
	ClaimReference string
	Outcome        refundVerificationOutcome
	Lane           string
	Actor          string
	Role           string
	PackVersion    string
	At             time.Time
}

func insertRefundVerificationOutcome(ctx context.Context, tx pgx.Tx,
	row verificationOutcomeRow,
) error {
	_, err := tx.Exec(ctx, `INSERT INTO payments.refund_verification_outcome
		(claim_reference, recommendation, evidence_sha256, rationale, lane,
		 actor, role, pack_version, recorded_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		row.ClaimReference, row.Outcome.recommendation, row.Outcome.evidenceSHA256,
		row.Outcome.rationale, row.Lane, row.Actor, row.Role, row.PackVersion, row.At)
	return err
}

func (s refundClaims) recordVerificationOutcome(ctx context.Context, actor auth.Principal,
	reference string, req RefundVerificationOutcomeRequest,
) (RefundClaim, error) {
	if err := s.ready(); err != nil {
		return RefundClaim{}, err
	}
	in, err := validateRefundVerificationOutcome(req)
	if err != nil {
		return RefundClaim{}, err
	}
	if !s.officer(actor) {
		return RefundClaim{}, domain.NewForbidden(domain.ReasonRoleMissing,
			refundRolesPointer, refundRolesDetail)
	}
	var out RefundClaim
	err = s.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		result, err := s.recordVerificationOutcomeTx(ctx, tx, actor, reference, in)
		if err != nil {
			return err
		}
		out = result
		return nil
	})
	return out, err
}

func (s refundClaims) recordVerificationOutcomeTx(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, reference string, in refundVerificationOutcome,
) (RefundClaim, error) {
	claim, err := lockRefundClaim(ctx, tx, reference)
	if err != nil {
		return RefundClaim{}, err
	}
	score, err := loadRefundRiskScore(ctx, tx, claim.Reference)
	if errors.Is(err, domain.ErrNotFound) {
		return RefundClaim{}, domain.NewConflict(domain.ReasonInvalidState,
			refundStatePointer, refundVerificationStateDetail)
	}
	if err != nil {
		return RefundClaim{}, err
	}
	if err := checkRefundVerificationState(claim, score); err != nil {
		return RefundClaim{}, err
	}
	lane, err := effectiveRefundLane(ctx, tx, claim.Reference, score)
	if err != nil {
		return RefundClaim{}, err
	}
	role := refundOfficerRole(s.pack, actor)
	now := s.clock.Now().UTC().Truncate(time.Microsecond)
	review, pin, err := s.openRefundApproval(ctx, tx, actor.ID, claim, now)
	if err != nil {
		return RefundClaim{}, err
	}
	if err := insertRefundVerificationOutcome(ctx, tx, verificationOutcomeRow{
		ClaimReference: claim.Reference, Outcome: in, Lane: lane,
		Actor: string(actor.ID), Role: role, PackVersion: s.pack.Edition, At: now,
	}); err != nil {
		return RefundClaim{}, err
	}
	next := claim
	next.State, next.Revision = refundPendingApproval, claim.Revision+1
	if err := updateRefundClaim(ctx, tx, next); err != nil {
		return RefundClaim{}, err
	}
	progress, err := refundApprovalProgress(refundApprovalReview(review, pin), nil)
	if err != nil {
		return RefundClaim{}, approvalInvalidVotesError()
	}
	applyRefundApprovalProgress(&next, progress)
	if err := s.writeVerificationOutcomeHistory(ctx, tx, actor, in, lane, claim, next); err != nil {
		return RefundClaim{}, err
	}
	return next, nil
}

func (s refundClaims) writeVerificationOutcomeHistory(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, in refundVerificationOutcome, lane string,
	before, after RefundClaim,
) error {
	return WriteHistory(ctx, tx, s.writer, HistoryChange{
		Record: auditRecordForVerificationOutcome(actor, in, lane, before, after, s.pack.Edition),
		Before: before, After: after,
	})
}

func auditRecordForVerificationOutcome(actor auth.Principal, in refundVerificationOutcome,
	lane string, before, after RefundClaim, edition string,
) audit.HistoryRecord {
	return audit.HistoryRecord{
		Target: after.Reference, TargetKind: refundClaimKind,
		TargetRevision: after.Revision, PreviousRevision: before.Revision,
		PreviousState: before.State, NextState: after.State,
		TaxpayerReference: after.TaxpayerReference, Action: refundVerificationOutcomeAction,
		Actor: actor.ID, Office: string(actor.Office), Channel: channelForPaymentActor(actor),
		Reason: in.rationale, BasisReference: edition,
		ChangedFields: []string{instructionStateField, refundDecisionChangedFieldName,
			refundVerificationRecommendationField, refundVerificationEvidenceField,
			refundVerificationLaneField},
		Metadata: map[string]any{
			refundVerificationRecommendationField: in.recommendation,
			refundVerificationEvidenceField:       in.evidenceSHA256,
			refundVerificationLaneField:           lane,
		},
	}
}

func (s refundClaims) overrideRefundLane(ctx context.Context, actor auth.Principal,
	reference string, req RefundLaneOverrideRequest,
) (RefundLaneOverride, error) {
	if err := s.ready(); err != nil {
		return RefundLaneOverride{}, err
	}
	lane, rationale, err := validateRefundLaneOverride(req)
	if err != nil {
		return RefundLaneOverride{}, err
	}
	if !s.officer(actor) {
		return RefundLaneOverride{}, domain.NewForbidden(domain.ReasonRoleMissing,
			refundRolesPointer, refundRolesDetail)
	}
	var out RefundLaneOverride
	err = s.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		result, err := s.overrideRefundLaneTx(ctx, tx, actor, reference, lane, rationale)
		if err != nil {
			return err
		}
		out = result
		return nil
	})
	return out, err
}

func (s refundClaims) overrideRefundLaneTx(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, reference, lane, rationale string,
) (RefundLaneOverride, error) {
	claim, err := lockRefundClaim(ctx, tx, reference)
	if err != nil {
		return RefundLaneOverride{}, err
	}
	if err := checkRefundLaneState(claim); err != nil {
		return RefundLaneOverride{}, err
	}
	score, err := loadRefundRiskScore(ctx, tx, claim.Reference)
	if errors.Is(err, domain.ErrNotFound) {
		return RefundLaneOverride{}, domain.NewConflict(domain.ReasonInvalidState,
			refundStatePointer, refundLaneStateDetail)
	}
	if err != nil {
		return RefundLaneOverride{}, err
	}
	pending, found, err := loadPendingRefundLaneOverride(ctx, tx, claim.Reference)
	if err != nil {
		return RefundLaneOverride{}, err
	}
	if found {
		return s.confirmRefundLaneOverrideTx(ctx, tx, actor, claim, pending, lane)
	}
	return s.proposeRefundLaneOverrideTx(ctx, tx, refundLaneProposal{
		actor: actor, claim: claim, score: score, lane: lane, rationale: rationale,
	})
}

type refundLaneProposal struct {
	actor     auth.Principal
	claim     RefundClaim
	score     RefundRiskScore
	lane      string
	rationale string
}

func (s refundClaims) proposeRefundLaneOverrideTx(ctx context.Context, tx pgx.Tx,
	proposal refundLaneProposal,
) (RefundLaneOverride, error) {
	actor, claim, score := proposal.actor, proposal.claim, proposal.score
	lane, rationale := proposal.lane, proposal.rationale
	current, err := effectiveRefundLane(ctx, tx, claim.Reference, score)
	if err != nil {
		return RefundLaneOverride{}, err
	}
	if !refundLaneLower(current, lane) {
		return RefundLaneOverride{}, domain.NewConflict(domain.ReasonLaneNotLower,
			refundLanePointer, refundLaneNotLowerDetail)
	}
	now := s.clock.Now().UTC().Truncate(time.Microsecond)
	pending, err := insertRefundLaneOverride(ctx, tx, storedRefundLaneOverride{
		ClaimReference: claim.Reference, FromLane: current, ToLane: lane,
		Score: score.Score, Rationale: rationale, RequestedBy: actor.ID,
		State: RefundLaneOverridePending, RequestedAt: now,
	}, s.pack.Edition)
	if err != nil {
		return RefundLaneOverride{}, err
	}
	if err := s.writeLaneOverrideHistory(ctx, tx, laneOverrideHistory{
		actor: actor, claim: claim, before: nil, after: pending,
		action: refundLaneOverrideRequestedAction, reason: rationale,
	}); err != nil {
		return RefundLaneOverride{}, err
	}
	return pending.view(), nil
}

func (s refundClaims) confirmRefundLaneOverrideTx(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, claim RefundClaim, pending storedRefundLaneOverride, lane string,
) (RefundLaneOverride, error) {
	if pending.ToLane != lane {
		return RefundLaneOverride{}, domain.NewConflict(domain.ReasonInvalidState,
			refundLanePointer, refundLanePendingDetail)
	}
	if actor.ID == pending.RequestedBy {
		return RefundLaneOverride{}, domain.NewForbidden(domain.ReasonMakerIsApprover,
			refundLaneMakerPointer, refundLaneMakerDetail)
	}
	now := s.clock.Now().UTC().Truncate(time.Microsecond)
	confirmed, err := confirmRefundLaneOverride(ctx, tx, pending.ID, actor.ID, now)
	if err != nil {
		return RefundLaneOverride{}, err
	}
	if err := s.writeLaneOverrideHistory(ctx, tx, laneOverrideHistory{
		actor: actor, claim: claim, before: &pending, after: confirmed,
		action: refundLaneOverrideConfirmedAction, reason: pending.Rationale,
	}); err != nil {
		return RefundLaneOverride{}, err
	}
	return confirmed.view(), nil
}

type laneOverrideHistory struct {
	actor  auth.Principal
	claim  RefundClaim
	before *storedRefundLaneOverride
	after  storedRefundLaneOverride
	action string
	reason string
}

func (s refundClaims) writeLaneOverrideHistory(ctx context.Context, tx pgx.Tx,
	change laneOverrideHistory,
) error {
	var before any
	if change.before != nil {
		before = change.before.view()
	}
	return WriteHistory(ctx, tx, s.writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: change.claim.Reference, TargetKind: refundClaimKind,
			TargetRevision: change.claim.Revision, PreviousRevision: change.claim.Revision,
			PreviousState: change.claim.State, NextState: change.claim.State,
			TaxpayerReference: change.claim.TaxpayerReference, Action: change.action,
			Actor: change.actor.ID, Office: string(change.actor.Office),
			Channel: channelForPaymentActor(change.actor), CorrelationReference: api.RequestID(ctx),
			Reason: change.reason, BasisReference: s.pack.Edition,
			ChangedFields: []string{refundLaneOverrideField, refundRiskLaneField, refundRiskScoreField},
			Metadata: map[string]any{
				refundRiskScoreField: change.after.Score,
				refundRiskLaneField:  change.after.FromLane,
				refundLaneOverrideField: map[string]string{
					"to_lane": change.after.ToLane,
				},
			},
		},
		Before: before, After: change.after.view(),
	})
}
