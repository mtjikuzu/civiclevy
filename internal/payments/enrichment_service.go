package payments

import (
	"context"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/payments/risk"
)

func (s refundClaims) enrichmentReady() error {
	if s.db == nil || s.pack == nil || s.clock == nil || s.writer == nil {
		return domain.ErrUnavailable
	}
	return nil
}

func (s refundClaims) requireEnrichmentService(actor auth.Principal) error {
	if !actor.HasRole(auth.RoleService) {
		return domain.NewForbidden(domain.ReasonRoleMissing, refundRolesPointer,
			enrichmentAnswerAccess.Description)
	}
	return nil
}

func (s refundClaims) startEnrichment(ctx context.Context, tx pgx.Tx,
	claim RefundClaim, correlation string, at time.Time,
) error {
	policy, ok := s.pack.RefundEnrichment(claim.TaxType)
	if !ok || policy.AnswerHours < 1 || s.enrichment == nil || s.writer == nil {
		return domain.ErrUnavailable
	}
	at = at.UTC().Truncate(time.Microsecond)
	inserted, err := insertEnrichmentRequest(ctx, tx, storedEnrichmentRequest{
		ClaimReference: claim.Reference, TaxType: claim.TaxType,
		State: EnrichmentStateSent, TimeoutAction: policy.OnTimeout,
		RequestedAt: at, DeadlineAt: at.Add(time.Duration(policy.AnswerHours) * time.Hour),
		PackVersion: s.pack.Edition,
	})
	if err != nil {
		return err
	}
	if err := s.enrichment.Send(ctx, EnrichmentCheck{
		Reference: inserted.Reference, ClaimReference: claim.Reference,
		TaxType: claim.TaxType, Amount: claim.Amount, RequestedAt: inserted.RequestedAt,
	}); err != nil {
		return err
	}
	if err := s.writeEnrichmentHistory(ctx, tx, enrichmentHistoryChange{
		after: inserted, action: enrichmentRequestSentAction, actor: Source,
		correlation: correlation,
		fields: []string{instructionStateField, enrichmentReferenceField,
			enrichmentTimeoutField, enrichmentDeadlineField},
		metadata: map[string]any{
			enrichmentReferenceField: inserted.Reference,
			enrichmentTimeoutField:   inserted.TimeoutAction,
			enrichmentDeadlineField:  inserted.DeadlineAt.Format(enrichmentDeadlineFormat),
		},
	}); err != nil {
		return err
	}
	return WriteHistory(ctx, tx, s.writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: claim.Reference, TargetKind: refundClaimKind, TargetRevision: claim.Revision,
			PreviousRevision: claim.Revision, PreviousState: claim.State, NextState: claim.State,
			TaxpayerReference: claim.TaxpayerReference, Action: refundEnrichmentRequestedAct,
			Actor: domain.PrincipalID(Source), Channel: audit.ChannelService,
			CorrelationReference: correlation, BasisReference: s.pack.Edition,
			ChangedFields: []string{enrichmentReferenceField, enrichmentDeadlineField},
			Metadata: map[string]any{
				enrichmentReferenceField: inserted.Reference,
				enrichmentDeadlineField:  inserted.DeadlineAt.Format(enrichmentDeadlineFormat),
			},
		},
		After: claim,
	})
}

func (s refundClaims) answerEnrichment(ctx context.Context, actor auth.Principal,
	reference string, req EnrichmentAnswerRequest,
) (EnrichmentRequest, error) {
	if err := s.enrichmentReady(); err != nil {
		return EnrichmentRequest{}, err
	}
	if err := s.requireEnrichmentService(actor); err != nil {
		return EnrichmentRequest{}, err
	}
	answer, err := normalizeEnrichmentAnswer(req.Answer)
	if err != nil {
		return EnrichmentRequest{}, err
	}
	now := s.clock.Now().UTC().Truncate(time.Microsecond)
	var out EnrichmentRequest
	err = s.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		before, err := lockEnrichmentRequest(ctx, tx, reference)
		if err != nil {
			return err
		}
		apply, err := enrichmentAnswerResult(before, answer, now)
		if err != nil {
			return err
		}
		if !apply {
			out = before.view()
			return nil
		}
		next := before
		next.State, next.Answer, next.ResolvedAt = EnrichmentStateAnswered, answer, &now
		next.Revision++
		if err := updateEnrichmentRequest(ctx, tx, next); err != nil {
			return err
		}
		if err := s.writeEnrichmentHistory(ctx, tx, enrichmentHistoryChange{
			before: before, after: next, action: enrichmentRequestAnsweredAct,
			actor: actor.ID, correlation: api.RequestID(ctx),
			fields:   []string{instructionStateField, enrichmentAnswerField, enrichmentResolvedAtField},
			metadata: map[string]any{enrichmentAnswerField: answer},
		}); err != nil {
			return err
		}
		if err := s.applyEnrichmentToClaim(ctx, tx, next, api.RequestID(ctx), now,
			enrichmentOutcome{reference: next.Reference, answer: answer}); err != nil {
			return err
		}
		out = next.view()
		return nil
	})
	return out, err
}

func (s refundClaims) applyEnrichmentToClaim(ctx context.Context, tx pgx.Tx,
	request storedEnrichmentRequest, correlation string, at time.Time, outcome enrichmentOutcome,
) error {
	claim, err := lockRefundClaim(ctx, tx, request.ClaimReference)
	if err != nil {
		return err
	}
	if claim.State != refundReserved {
		return nil
	}
	lane := enrichmentLane(outcome.answer, outcome.timeoutAction)
	return s.applyEnrichmentLane(ctx, tx, claim, lane, correlation, at, outcome)
}

func (s refundClaims) applyEnrichmentLane(ctx context.Context, tx pgx.Tx,
	claim RefundClaim, lane, correlation string, at time.Time, outcome enrichmentOutcome,
) error {
	score, err := loadRefundRiskScore(ctx, tx, claim.Reference)
	if err != nil {
		return err
	}
	if score.Lane != lane {
		if err := updateRefundRiskLane(ctx, tx, claim.Reference, lane); err != nil {
			return err
		}
		score.Lane = lane
	}
	amount, err := s.pack.MoneyMinor(claim.Amount)
	if err != nil {
		return domain.ErrUnavailable
	}
	cfg, err := risk.FromPack(s.pack)
	if err != nil {
		return err
	}
	effect, err := loadActiveBreakerEffect(ctx, tx, s.pack, claim.TaxType, lane, cfg.AutomaticBandMinor)
	if err != nil {
		return err
	}
	fields, metadata := enrichmentRiskMetadata(outcome)
	return s.applyRefundRiskRoute(ctx, tx, refundRiskAssessment{
		claim: claim, route: routeRefundRiskWithBreakers(lane, amount, effect.bandMinor, effect.pause),
		result:      risk.Result{Score: score.Score, Lane: lane, Rules: score.Rules},
		correlation: correlation, at: at, extraFields: fields, metadata: metadata,
	})
}

func enrichmentRiskMetadata(outcome enrichmentOutcome) ([]string, map[string]any) {
	fields := []string{enrichmentReferenceField}
	metadata := map[string]any{enrichmentReferenceField: outcome.reference}
	if outcome.answer != "" {
		fields = append(fields, enrichmentAnswerField)
		metadata[enrichmentAnswerField] = outcome.answer
	}
	if outcome.timeoutAction != "" {
		fields = append(fields, enrichmentTimeoutField)
		metadata[enrichmentTimeoutField] = outcome.timeoutAction
	}
	return fields, metadata
}

type enrichmentHistoryChange struct {
	before      storedEnrichmentRequest
	after       storedEnrichmentRequest
	action      string
	actor       domain.PrincipalID
	correlation string
	jobRun      string
	fields      []string
	metadata    map[string]any
}

func (s refundClaims) writeEnrichmentHistory(ctx context.Context, tx pgx.Tx,
	change enrichmentHistoryChange,
) error {
	if s.writer == nil {
		return domain.ErrUnavailable
	}
	record := audit.HistoryRecord{
		Target: change.after.Reference, TargetKind: enrichmentRequestKind,
		TargetRevision: change.after.Revision, PreviousRevision: change.before.Revision,
		PreviousState: change.before.State, NextState: change.after.State,
		Action: change.action, Actor: change.actor, Channel: audit.ChannelService,
		CorrelationReference: change.correlation, ChangedFields: change.fields,
		Metadata: change.metadata,
	}
	var before any
	if change.before.Reference != "" {
		before = change.before.view()
	}
	return WriteHistory(ctx, tx, s.writer, HistoryChange{
		Record: record, Before: before, After: change.after.view(), JobRun: change.jobRun,
	})
}

func (s refundClaims) expireEnrichment(ctx context.Context, tx pgx.Tx,
	run JobRun,
) (string, error) {
	if s.pack == nil {
		return "", domain.ErrUnavailable
	}
	afterID, err := enrichmentCheckpoint(run.Checkpoint)
	if err != nil {
		return "", err
	}
	at := run.Cutoff.UTC().Truncate(time.Microsecond)
	row, found, err := lockNextDueEnrichment(ctx, tx, at, afterID)
	if err != nil || !found {
		return "", err
	}
	if err := s.expireEnrichmentRequest(ctx, tx, row, run, at); err != nil {
		return "", err
	}
	return strconv.FormatInt(row.ID, 10), nil
}

func (s refundClaims) expireEnrichmentRequest(ctx context.Context, tx pgx.Tx,
	before storedEnrichmentRequest, run JobRun, at time.Time,
) error {
	next := before
	next.State, next.ResolvedAt = EnrichmentStateExpired, &at
	next.Revision++
	if err := updateEnrichmentRequest(ctx, tx, next); err != nil {
		return err
	}
	runID := strconv.FormatInt(run.ID, 10)
	if err := s.writeEnrichmentHistory(ctx, tx, enrichmentHistoryChange{
		before: before, after: next, action: enrichmentRequestExpiredAction,
		actor: domain.PrincipalID(Source), correlation: "payments-job-" + runID, jobRun: runID,
		fields:   []string{instructionStateField, enrichmentTimeoutField, enrichmentResolvedAtField},
		metadata: map[string]any{enrichmentTimeoutField: next.TimeoutAction},
	}); err != nil {
		return err
	}
	return s.applyEnrichmentToClaim(ctx, tx, next, "payments-job-"+runID, at,
		enrichmentOutcome{reference: next.Reference, timeoutAction: next.TimeoutAction})
}
