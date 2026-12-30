package payments

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func decodePlanSettled(event delivery.Event) (InstructionAnswer, bool, error) {
	var payload struct {
		domain.PayloadSchema
		PlanReference     string `json:"plan_reference"`
		JournalReference  string `json:"journal_reference"`
		AcceleratedAmount string `json:"accelerated_amount"`
	}
	if err := json.Unmarshal(event.Data, &payload); err != nil {
		return InstructionAnswer{}, false, fmt.Errorf("%w: decode plan_settled: %w",
			domain.ErrMalformedPayload, err)
	}
	if err := checkAnswerSchema(payload.SchemaID, payload.SchemaVersion, SchemaPlanSettled); err != nil {
		return InstructionAnswer{}, false, err
	}
	if strings.TrimSpace(payload.PlanReference) == "" ||
		payload.PlanReference != event.Subject ||
		strings.TrimSpace(payload.JournalReference) == "" ||
		strings.TrimSpace(payload.AcceleratedAmount) == "" {
		return InstructionAnswer{}, false, domain.ErrMalformedPayload
	}
	return InstructionAnswer{
		EventID: event.ID, Source: Source, Message: PlanSettledAction,
		Outcome: InstructionStateAnswered, Reference: payload.PlanReference,
		LedgerReference: payload.JournalReference, Standalone: true,
	}, true, nil
}

func decodePlanUnwound(event delivery.Event) (InstructionAnswer, bool, error) {
	var payload struct {
		domain.PayloadSchema
		PlanReference     string `json:"plan_reference"`
		JournalReference  string `json:"journal_reference"`
		AcceleratedAmount string `json:"accelerated_amount"`
	}
	if err := json.Unmarshal(event.Data, &payload); err != nil {
		return InstructionAnswer{}, false, fmt.Errorf("%w: decode plan_unwound: %w",
			domain.ErrMalformedPayload, err)
	}
	if err := checkAnswerSchema(payload.SchemaID, payload.SchemaVersion, SchemaPlanUnwound); err != nil {
		return InstructionAnswer{}, false, err
	}
	if strings.TrimSpace(payload.PlanReference) == "" ||
		payload.PlanReference != event.Subject ||
		strings.TrimSpace(payload.JournalReference) == "" ||
		strings.TrimSpace(payload.AcceleratedAmount) == "" {
		return InstructionAnswer{}, false, domain.ErrMalformedPayload
	}
	return InstructionAnswer{
		EventID: event.ID, Source: Source, Message: PlanUnwoundAction,
		Outcome: InstructionStateAnswered, Reference: payload.PlanReference,
		LedgerReference:   payload.JournalReference,
		AcceleratedAmount: payload.AcceleratedAmount, Standalone: true,
	}, true, nil
}

// PlanApplySettlementAnswer marks an active or in-grace plan completed when
// the ledger reports its last instalment settled. Any other state stays as
// it is so a redelivered settlement cannot move the plan again.
func planApplySettlementAnswer(plan Plan, answer InstructionAnswer) (Plan, bool, error) {
	if answer.Reference != plan.Reference {
		return plan, false, domain.ErrConflict
	}
	if plan.State != PlanStateActive && plan.State != PlanStateInGrace {
		return plan, false, nil
	}
	plan.State = PlanStateCompleted
	plan.Revision++
	return plan, true, nil
}

func (s planAnswers) answerCompletion(ctx context.Context, tx pgx.Tx, answer InstructionAnswer) error {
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
	after, changed, err := planApplySettlementAnswer(before, answer)
	if err != nil || !changed {
		return err
	}
	now := s.clock.Now().UTC()
	after.UpdatedAt = now
	row = planUpdatedRow(row, after, now)
	if err := updatePlanRow(ctx, tx, row, before.Revision); err != nil {
		return err
	}
	if err := publishPlanCompleted(ctx, tx, after, now); err != nil {
		return err
	}
	return s.writeCompletionHistory(ctx, tx, answer, before, after)
}

func publishPlanCompleted(ctx context.Context, tx pgx.Tx, plan Plan, at time.Time) error {
	data, err := json.Marshal(planCompletedPayload(plan))
	if err != nil {
		return fmt.Errorf("encode plan completed payload: %w", err)
	}
	return appendPaymentEvent(ctx, tx, Event{
		ID: PlanCompletedAction + ":" + plan.Reference, Type: PlanCompletedType,
		Subject: plan.Reference, Time: at.UTC(), Data: data,
	}, plan.Revision)
}

func (s planAnswers) writeCompletionHistory(ctx context.Context, tx pgx.Tx,
	answer InstructionAnswer, before, after Plan,
) error {
	return WriteHistory(ctx, tx, s.writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: after.Reference, TargetKind: planTargetKind,
			TargetRevision: after.Revision, PreviousRevision: before.Revision,
			TaxpayerReference: after.TaxpayerReference, Action: planActionCompleted,
			PreviousState: before.State, NextState: after.State,
			Actor: accountingActor, Channel: audit.ChannelService,
			CorrelationReference: answer.EventID, BasisReference: answer.LedgerReference,
			ChangedFields: []string{planFieldState, planFieldRevision},
		},
		Before: before, After: after,
	})
}
