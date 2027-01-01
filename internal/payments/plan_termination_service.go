package payments

import (
	"context"
	"crypto/rand"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const planTerminationRoleDetail = "A Payments officer is required."

type planTerminationHistory struct {
	Before      *storedPlanTermination
	After       storedPlanTermination
	Action      string
	Actor       domain.PrincipalID
	Channel     string
	Reason      string
	Basis       string
	Correlation string
	JobRun      string
}

func writePlanTerminationHistory(ctx context.Context, tx pgx.Tx, writer *audit.Writer,
	change planTerminationHistory,
) error {
	var before any
	previousRevision := 0
	previousState := ""
	if change.Before != nil {
		previousRevision = change.Before.Revision
		previousState = change.Before.State
		before = change.Before.view()
	}
	return WriteHistory(ctx, tx, writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: change.After.Reference, TargetKind: planTerminationTargetKind,
			TargetRevision: change.After.Revision, PreviousRevision: previousRevision,
			Action: change.Action, Actor: change.Actor, Channel: change.Channel,
			Outcome: audit.OutcomeSuccess, PreviousState: previousState,
			NextState: change.After.State, Reason: change.Reason,
			ChangedFields: []string{planFieldState, planFieldRevision},
			Purpose:       planTerminationPurpose, BasisReference: change.Basis,
			CorrelationReference: change.Correlation,
		},
		Before: before, After: change.After.view(), JobRun: change.JobRun,
	})
}

// ProposeTermination opens a termination proposal for an active or in-grace plan.
func (s *PlanService) ProposeTermination(ctx context.Context, actor auth.Principal,
	requestID, reference string, req PlanTerminationRequest,
) (PlanTermination, error) {
	if err := s.available(); err != nil {
		return PlanTermination{}, err
	}
	if !hasManagePaymentsRole(actor, s.pack) {
		return PlanTermination{}, domain.NewForbidden(domain.ReasonRoleMissing,
			planRolesPointer, planTerminationRoleDetail)
	}
	reference = strings.TrimSpace(reference)
	if reference == "" {
		return PlanTermination{}, domain.ErrNotFound
	}
	var out PlanTermination
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		row, found, err := lockPlanByReference(ctx, tx, reference)
		if err != nil {
			return err
		}
		if !found {
			return domain.ErrNotFound
		}
		if row.State != PlanStateActive && row.State != PlanStateInGrace {
			return planNotActive()
		}
		record, err := loadPlanRecord(ctx, tx, row)
		if err != nil {
			return err
		}
		before, err := record.view()
		if err != nil {
			return err
		}
		action := planAction{actor: actor, requestID: requestID,
			reason: strings.TrimSpace(req.Reason), at: s.clock.Now().UTC()}
		out, err = s.proposeTerminationInTx(ctx, tx, row, before, action)
		return err
	})
	if err != nil {
		return PlanTermination{}, err
	}
	return out, nil
}

func (s *PlanService) proposeTerminationInTx(ctx context.Context, tx pgx.Tx,
	row storedPlan, before Plan, action planAction,
) (PlanTermination, error) {
	reference := planTerminationReference + strings.ToLower(rand.Text())
	review, err := s.approvals.openTx(ctx, tx, OpenReview{
		TargetKind: planTerminationApprovalKind, TargetReference: reference,
		Maker: action.actor.ID, Amount: before.Arrears,
	}, action.at)
	if err != nil {
		return PlanTermination{}, err
	}
	termination := storedPlanTermination{
		Reference: reference, PlanReference: before.Reference,
		State: PlanTerminationProposed, Reason: action.reason,
		Maker: action.actor.ID, ApprovalID: review.ID, Revision: 1,
		CreatedAt: action.at, UpdatedAt: action.at,
	}
	if err := insertPlanTermination(ctx, tx, termination); err != nil {
		return PlanTermination{}, err
	}
	if err := s.recordTerminationHistory(ctx, tx, nil, termination,
		planActionTerminationProposed, action); err != nil {
		return PlanTermination{}, err
	}
	if err := s.movePlanInTx(ctx, tx, row, before, planActionTerminating,
		planActionTerminating, action); err != nil {
		return PlanTermination{}, err
	}
	return termination.view(), nil
}

// DecideTermination approves or rejects a proposed plan termination.
func (s *PlanService) DecideTermination(ctx context.Context, actor auth.Principal,
	requestID, reference string, req PlanTerminationDecisionRequest,
) (PlanTermination, error) {
	if err := s.available(); err != nil {
		return PlanTermination{}, err
	}
	if req.Revision < 0 {
		return PlanTermination{}, planRevisionValidation()
	}
	if err := planTerminationIssue(req); err != nil {
		return PlanTermination{}, err
	}
	reference = strings.TrimSpace(reference)
	if reference == "" {
		return PlanTermination{}, domain.ErrNotFound
	}
	action := planAction{actor: actor, requestID: requestID,
		reason: strings.TrimSpace(req.Reason), at: s.clock.Now().UTC()}
	var out PlanTermination
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		out, err = s.decideTerminationInTx(ctx, tx, reference, req, action)
		return err
	})
	if err != nil {
		return PlanTermination{}, err
	}
	return out, nil
}

func (s *PlanService) decideTerminationInTx(ctx context.Context, tx pgx.Tx,
	reference string, req PlanTerminationDecisionRequest, action planAction,
) (PlanTermination, error) {
	row, planRow, err := s.lockTerminationDecision(ctx, tx, reference)
	if err != nil {
		return PlanTermination{}, err
	}
	if err := checkTerminationDecision(row, planRow, req, action.actor); err != nil {
		return PlanTermination{}, err
	}
	record, err := loadPlanRecord(ctx, tx, planRow)
	if err != nil {
		return PlanTermination{}, err
	}
	before, err := record.view()
	if err != nil {
		return PlanTermination{}, err
	}
	if strings.TrimSpace(req.Decision) == PlanDecisionApprove {
		return s.approveTermination(ctx, tx, row, planRow, before, action)
	}
	return s.rejectTermination(ctx, tx, row, planRow, before, action)
}

func (s *PlanService) lockTerminationDecision(ctx context.Context, tx pgx.Tx,
	reference string,
) (storedPlanTermination, storedPlan, error) {
	loaded, found, err := loadPlanTermination(ctx, tx, reference)
	if err != nil || !found {
		return storedPlanTermination{}, storedPlan{}, terminationMissing(err)
	}
	planRow, found, err := lockPlanByReference(ctx, tx, loaded.PlanReference)
	if err != nil || !found {
		return storedPlanTermination{}, storedPlan{}, terminationMissing(err)
	}
	row, found, err := lockPlanTermination(ctx, tx, reference)
	if err != nil || !found {
		return storedPlanTermination{}, storedPlan{}, terminationMissing(err)
	}
	return row, planRow, nil
}

func terminationMissing(err error) error {
	if err == nil {
		return domain.ErrNotFound
	}
	return err
}

func checkTerminationDecision(row storedPlanTermination, planRow storedPlan,
	req PlanTerminationDecisionRequest, actor auth.Principal,
) error {
	if req.Revision > 0 && req.Revision != row.Revision {
		return planRevisionConflict()
	}
	if row.State != PlanTerminationProposed || planRow.State != PlanStateTerminating {
		return planNotActive()
	}
	if actor.ID == row.Maker {
		return domain.NewForbidden(domain.ReasonMakerIsApprover,
			planTerminationMakerPointer, planReasonMakerApprover)
	}
	return nil
}

func (s *PlanService) approveTermination(ctx context.Context, tx pgx.Tx,
	row storedPlanTermination, planRow storedPlan, before Plan, action planAction,
) (PlanTermination, error) {
	if row.ApprovalID <= 0 {
		return PlanTermination{}, planNoApprovalReview()
	}
	result, err := s.approvals.voteTx(ctx, tx, CastVote{
		ApprovalID: row.ApprovalID, Actor: action.actor,
	})
	if err != nil {
		return PlanTermination{}, err
	}
	if !result.Complete {
		if err := s.recordTerminationHistory(ctx, tx, &row, row,
			planActionTerminationVoted, action); err != nil {
			return PlanTermination{}, err
		}
		return row.view(), nil
	}
	items, err := loadPlanWatchInstalments(ctx, tx, row.PlanReference)
	if err != nil {
		return PlanTermination{}, err
	}
	paid, err := s.planArrearsClear(items, action.at)
	if err != nil {
		return PlanTermination{}, err
	}
	if row.Defaulted && paid {
		return s.cancelTerminationArrearsPaid(ctx, tx, row, planRow, before, action)
	}
	if err := appendPlanTerminatedInstruction(ctx, tx, s.pack, before, items, action.at); err != nil {
		return PlanTermination{}, err
	}
	previous := row
	row.State = PlanTerminationApproved
	row.DecidedBy = action.actor.ID
	row.DecisionReason = action.reason
	row.Revision++
	row.UpdatedAt = action.at
	if err := updatePlanTermination(ctx, tx, row, previous.Revision); err != nil {
		return PlanTermination{}, err
	}
	if err := s.recordTerminationHistory(ctx, tx, &previous, row,
		planActionTerminationApproved, action); err != nil {
		return PlanTermination{}, err
	}
	return row.view(), nil
}

func (s *PlanService) planArrearsClear(items []planWatchInstalment, at time.Time) (bool, error) {
	day, err := s.pack.LocalDay(at)
	if err != nil {
		return false, err
	}
	return planTerminationArrearsClear(items, day)
}

func (s *PlanService) cancelTerminationArrearsPaid(ctx context.Context, tx pgx.Tx,
	row storedPlanTermination, planRow storedPlan, before Plan, action planAction,
) (PlanTermination, error) {
	previous := row
	row.State = PlanTerminationCancel
	row.DecidedBy = action.actor.ID
	row.DecisionReason = planTerminationReasonPaid
	row.Revision++
	row.UpdatedAt = action.at
	if err := updatePlanTermination(ctx, tx, row, previous.Revision); err != nil {
		return PlanTermination{}, err
	}
	action.reason = planTerminationReasonPaid
	if err := s.recordTerminationHistory(ctx, tx, &previous, row,
		planActionTerminationCancelled, action); err != nil {
		return PlanTermination{}, err
	}
	if err := s.movePlanInTx(ctx, tx, planRow, before, planActionTerminationCancelled,
		planActionTerminationCancelled, action); err != nil {
		return PlanTermination{}, err
	}
	return row.view(), nil
}

func (s *PlanService) rejectTermination(ctx context.Context, tx pgx.Tx,
	row storedPlanTermination, planRow storedPlan, before Plan, action planAction,
) (PlanTermination, error) {
	if row.ApprovalID <= 0 {
		return PlanTermination{}, planNoApprovalReview()
	}
	if err := authorizeApprovalRejection(ctx, tx, row.ApprovalID, action.actor); err != nil {
		return PlanTermination{}, err
	}
	if err := closeApproval(ctx, tx, row.ApprovalID, action.at); err != nil {
		return PlanTermination{}, err
	}
	previous := row
	row.State = PlanTerminationRejected
	row.DecidedBy = action.actor.ID
	row.DecisionReason = action.reason
	row.Revision++
	row.UpdatedAt = action.at
	if err := updatePlanTermination(ctx, tx, row, previous.Revision); err != nil {
		return PlanTermination{}, err
	}
	if err := s.recordTerminationHistory(ctx, tx, &previous, row,
		planActionTerminationRejected, action); err != nil {
		return PlanTermination{}, err
	}
	if err := s.movePlanInTx(ctx, tx, planRow, before, planActionTerminationCancelled,
		planActionTerminationRejected, action); err != nil {
		return PlanTermination{}, err
	}
	return row.view(), nil
}

func (s *PlanService) movePlanInTx(ctx context.Context, tx pgx.Tx, row storedPlan,
	before Plan, transition, event string, action planAction,
) error {
	next, err := planStateTransition(before.State, transition)
	if err != nil {
		return err
	}
	plan := before
	plan.State = next
	plan.Revision++
	plan.UpdatedAt = action.at
	updated := planUpdatedRow(row, plan, action.at)
	if err := updatePlanRow(ctx, tx, updated, before.Revision); err != nil {
		return err
	}
	return s.writeHistory(ctx, tx, planHistoryChange{
		action: action, before: before, after: plan, event: event,
		changedFields: []string{planFieldState, planFieldRevision},
	})
}

func (s *PlanService) recordTerminationHistory(ctx context.Context, tx pgx.Tx,
	before *storedPlanTermination, after storedPlanTermination, event string,
	action planAction,
) error {
	return writePlanTerminationHistory(ctx, tx, s.writer, planTerminationHistory{
		Before: before, After: after, Action: event, Actor: action.actor.ID,
		Channel: channelForPaymentActor(action.actor), Reason: action.reason,
		Basis: s.pack.Edition, Correlation: action.requestID,
	})
}

func appendPlanTerminatedInstruction(ctx context.Context, tx pgx.Tx,
	pack *countrypack.Pack, plan Plan, items []planWatchInstalment, at time.Time,
) error {
	day, err := pack.LocalDay(at)
	if err != nil {
		return err
	}
	penalty, err := planTerminationPenalty(pack, day, planUnpaidCapitalMinor(items))
	if err != nil {
		return err
	}
	_, err = AppendInstruction(ctx, tx, at, InstructionRequest{
		Message: PlanTerminatedAction, Reference: plan.Reference,
		Payload: planTerminatedPayload(plan, penalty),
	})
	return err
}
