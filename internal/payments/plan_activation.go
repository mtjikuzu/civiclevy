package payments

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func decodePlanBooked(event delivery.Event) (InstructionAnswer, bool, error) {
	var payload struct {
		domain.PayloadSchema
		PlanReference                 string   `json:"plan_reference"`
		InstalmentLiabilityReferences []string `json:"instalment_liability_references"`
	}
	if err := json.Unmarshal(event.Data, &payload); err != nil {
		return InstructionAnswer{}, false, fmt.Errorf("%w: decode plan_booked: %w",
			domain.ErrMalformedPayload, err)
	}
	if err := checkAnswerSchema(payload.SchemaID, payload.SchemaVersion, SchemaPlanBooked); err != nil {
		return InstructionAnswer{}, false, err
	}
	if strings.TrimSpace(payload.PlanReference) == "" ||
		payload.PlanReference != event.Subject ||
		!planLiabilityReferencesValid(payload.InstalmentLiabilityReferences) {
		return InstructionAnswer{}, false, domain.ErrMalformedPayload
	}
	return InstructionAnswer{
		EventID: event.ID, Source: Source, Message: PlanActivatedAction,
		Outcome: InstructionStateAnswered, Reference: payload.PlanReference,
		InstalmentLiabilityReferences: payload.InstalmentLiabilityReferences,
	}, true, nil
}

type planAnswers struct {
	store  *Store
	clock  clock.Clock
	writer *audit.Writer
}

// PlanAnswerHandlers binds plan activation and settlement transitions to the
// transaction that records each Accounting reply.
func PlanAnswerHandlers(store *Store, c clock.Clock) map[string]InstructionAnswerHandler {
	answers := planAnswers{store: store, clock: c, writer: audit.NewWriter(c)}
	return map[string]InstructionAnswerHandler{
		PlanActivatedAction: answers.answerActivation,
		PlanSettledAction:   answers.answerCompletion,
		PlanUnwoundAction:   answers.answerUnwound,
	}
}

func (s planAnswers) answerActivation(ctx context.Context, tx pgx.Tx, answer InstructionAnswer) error {
	if s.store == nil || s.clock == nil || s.writer == nil {
		return domain.ErrUnavailable
	}
	row, found, err := lockPlanByReference(ctx, tx, answer.Reference)
	if err != nil || !found {
		return err
	}
	record, err := loadPlanRecord(ctx, tx, row)
	if err != nil {
		return err
	}
	before, err := record.view()
	if err != nil {
		return err
	}
	after, changed, err := planApplyActivationAnswer(before, answer)
	if err != nil || !changed {
		return err
	}
	now := s.clock.Now().UTC()
	after.UpdatedAt = now
	row = planUpdatedRow(row, after, now)
	if err := updatePlanRow(ctx, tx, row, before.Revision); err != nil {
		return err
	}
	return s.writeActivationHistory(ctx, tx, answer, before, after)
}

func planUpdatedRow(row storedPlan, after Plan, now time.Time) storedPlan {
	row.State = after.State
	row.ApprovedBySystem = after.ApprovedBySystem
	row.DecidedBy = after.DecidedBy
	row.RejectionReason = after.RejectionReason
	row.RefusalReason = after.RefusalReason
	row.InstalmentLiabilityReferences = append([]string(nil), after.InstalmentLiabilityReferences...)
	row.Revision = after.Revision
	row.UpdatedAt = now
	return row
}

func (s planAnswers) writeActivationHistory(ctx context.Context, tx pgx.Tx,
	answer InstructionAnswer, before, after Plan,
) error {
	action := planActionActivated
	changed := []string{planFieldState, planFieldRevision, planFieldReferences}
	if answer.Outcome == InstructionStateRefused {
		action = planActionFailed
		changed = []string{planFieldState, planFieldRevision, planFieldRefusal,
			planFieldApprovedSystem, planFieldDecidedBy}
	}
	return WriteHistory(ctx, tx, s.writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: after.Reference, TargetKind: planTargetKind,
			TargetRevision: after.Revision, PreviousRevision: before.Revision,
			TaxpayerReference: after.TaxpayerReference, Action: action,
			PreviousState: before.State, NextState: after.State,
			Actor: accountingActor, Channel: audit.ChannelService,
			CorrelationReference: answer.EventID, ChangedFields: changed,
			Reason: answer.Reason,
		},
		Before: before, After: after,
	})
}
