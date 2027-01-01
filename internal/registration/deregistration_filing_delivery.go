package registration

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// DispatchDeregistrationFiling drains committed cases. Lock the oldest pending
// instruction without skipping locked rows so a restore cannot overtake it.
func (s *Service) DispatchDeregistrationFiling(ctx context.Context) error {
	receiver, ok := s.deregistrationFiling.(deregistrationFilingDelivery)
	if !ok {
		return nil
	}
	for {
		found := false
		err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			var ref, kind string
			var payload []byte
			err := tx.QueryRow(ctx, `SELECT reference,instruction,payload FROM deregistration_filing_instruction
    WHERE delivered_at IS NULL ORDER BY position LIMIT 1 FOR UPDATE`).Scan(&ref, &kind, &payload)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			found = true
			if err := s.receiveFiling(ctx, receiver, ref, kind, payload); err != nil {
				return err
			}
			_, err = tx.Exec(ctx, `UPDATE deregistration_filing_instruction SET delivered_at=$2 WHERE reference=$1`, ref, s.clock.Now().UTC())
			return err
		})
		if err != nil || !found {
			return err
		}
	}
}

// deregistrationFilingDelivery receives decoded instructions delivered from
// the registry's deregistration filing queue.
type deregistrationFilingDelivery interface {
	ReceiveRestoreInstruction(ctx context.Context, reference string, instruction FilingRestoreInstruction) error
	ReceiveFinalPeriodInstruction(ctx context.Context, reference string,
		instruction FilingFinalPeriodInstruction, prepare func(context.Context, FilingFinalPeriodInstruction) error) error
}

func (s *Service) receiveFiling(ctx context.Context, a deregistrationFilingDelivery, ref, kind string, payload []byte) error {
	switch kind {
	case FilingInstructionRestore:
		var restore FilingRestoreInstruction
		if err := restore.decode(ref, payload); err != nil {
			return err
		}
		return a.ReceiveRestoreInstruction(ctx, ref, restore)
	case FilingInstructionTruncate:
		var final FilingFinalPeriodInstruction
		if err := final.decode(ref, payload); err != nil {
			return err
		}
		return a.ReceiveFinalPeriodInstruction(ctx, ref, final, s.prepareFinalPeriods)
	default:
		return domain.ErrMalformedPayload
	}
}

func (s *Service) prepareFinalPeriods(ctx context.Context, in FilingFinalPeriodInstruction) error {
	for _, target := range in.Targets {
		if len(target.MissingReturns) == 0 {
			continue
		}
		if err := s.prepareDeregistrationReturns(ctx, in.Taxpayer, "", target.TaxType, target.DueDate, target.DueDate, in.EffectiveDate); err != nil {
			return err
		}
	}
	return nil
}

func (in *FilingRestoreInstruction) decode(ref string, raw []byte) error {
	if err := json.Unmarshal(raw, in); err != nil {
		return domain.ErrMalformedPayload
	}
	if err := in.CheckSchema(restoreSchema); err != nil {
		return err
	}
	if in.Reference != ref || in.Instruction != FilingInstructionRestore || in.CaseReference == "" || in.Taxpayer == "" || in.Targets == nil {
		return domain.ErrMalformedPayload
	}
	return nil
}

func (in *FilingFinalPeriodInstruction) decode(ref string, raw []byte) error {
	if err := json.Unmarshal(raw, in); err != nil {
		return domain.ErrMalformedPayload
	}
	if err := in.CheckSchema(finalPeriodSchema); err != nil {
		return err
	}
	if in.Reference != ref || in.Instruction != FilingInstructionTruncate || in.CaseReference == "" || in.Taxpayer == "" || in.EffectiveDate == "" || in.Targets == nil {
		return domain.ErrMalformedPayload
	}
	return nil
}
