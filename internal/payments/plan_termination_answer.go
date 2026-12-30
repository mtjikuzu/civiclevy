package payments

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type unwoundPlanChange struct {
	row           storedPlan
	before, after Plan
}

func (s planAnswers) answerUnwound(ctx context.Context, tx pgx.Tx,
	answer InstructionAnswer,
) error {
	if s.store == nil || s.clock == nil || s.writer == nil {
		return domain.ErrUnavailable
	}
	instruction, instructionFound, err := lockInstruction(ctx, tx, Source,
		PlanTerminatedAction, answer.Reference)
	if err != nil {
		return err
	}
	change, applied, err := lockAndApplyUnwound(ctx, tx, answer)
	if err != nil || !applied {
		return err
	}
	now := s.clock.Now().UTC()
	if err := saveUnwoundPlan(ctx, tx, change, now); err != nil {
		return err
	}
	if err := answerTerminatedInstruction(ctx, tx, instruction, instructionFound, answer, now); err != nil {
		return err
	}
	return writeUnwoundHistory(ctx, tx, s.writer, change, answer)
}

func lockAndApplyUnwound(ctx context.Context, tx pgx.Tx,
	answer InstructionAnswer,
) (unwoundPlanChange, bool, error) {
	row, found, err := lockPlanByReference(ctx, tx, answer.Reference)
	if err != nil || !found {
		return unwoundPlanChange{}, false, err
	}
	record, err := loadPlanRecord(ctx, tx, row)
	if err != nil {
		return unwoundPlanChange{}, false, err
	}
	before, err := record.view()
	if err != nil {
		return unwoundPlanChange{}, false, err
	}
	after, changed, err := planApplyUnwoundAnswer(before, answer, row.FractionalDigits)
	if err != nil || !changed {
		return unwoundPlanChange{}, false, err
	}
	return unwoundPlanChange{row: row, before: before, after: after}, true, nil
}

func saveUnwoundPlan(ctx context.Context, tx pgx.Tx, change unwoundPlanChange,
	now time.Time,
) error {
	_, minor, err := domain.ParseMoneyInput(change.after.AcceleratedAmount,
		change.row.FractionalDigits)
	if err != nil {
		return domain.ErrMalformedPayload
	}
	row := change.row
	row.State = change.after.State
	row.Revision = change.after.Revision
	row.UpdatedAt = now
	row.AcceleratedAmountMinor = &minor
	return updatePlanRow(ctx, tx, row, change.before.Revision)
}

func answerTerminatedInstruction(ctx context.Context, tx pgx.Tx,
	instruction instructionRecord, found bool, answer InstructionAnswer, now time.Time,
) error {
	if !found || instruction.State != InstructionStateSent {
		return nil
	}
	answer.Message = PlanTerminatedAction
	return recordInstructionAnswer(ctx, tx, instruction, answer, now)
}

func writeUnwoundHistory(ctx context.Context, tx pgx.Tx, writer *audit.Writer,
	change unwoundPlanChange, answer InstructionAnswer,
) error {
	return WriteHistory(ctx, tx, writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: change.after.Reference, TargetKind: planTargetKind,
			TargetRevision: change.after.Revision, PreviousRevision: change.before.Revision,
			TaxpayerReference: change.after.TaxpayerReference, Action: planActionTerminated,
			PreviousState: change.before.State, NextState: change.after.State,
			Actor: accountingActor, Channel: audit.ChannelService,
			CorrelationReference: answer.EventID, BasisReference: answer.LedgerReference,
			ChangedFields: []string{planFieldState, planFieldRevision, planFieldAccelerated},
		},
		Before: change.before, After: change.after,
	})
}
