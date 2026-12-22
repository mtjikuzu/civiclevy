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
	receiver, ok := s.deregistrationFiling.(*LocalSuspensionFilingAdapter)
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

func (s *Service) receiveFiling(ctx context.Context, a *LocalSuspensionFilingAdapter, ref, kind string, payload []byte) error {
	var restore FilingRestoreInstruction
	var final FilingFinalPeriodInstruction
	switch kind {
	case FilingInstructionRestore:
		if err := restore.decode(ref, payload); err != nil {
			return err
		}
	case FilingInstructionTruncate:
		if err := final.decode(ref, payload); err != nil {
			return err
		}
	default:
		return domain.ErrMalformedPayload
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.received[ref] != 0 {
		return nil
	}
	if a.received == nil {
		a.received = make(map[string]int)
	}
	if kind == FilingInstructionRestore {
		a.restores = append(a.restores, restore)
	} else {
		if err := s.prepareFinalPeriods(ctx, final); err != nil {
			return err
		}
		a.finalPeriods = append(a.finalPeriods, final)
	}
	a.received[ref] = len(a.received) + 1
	return nil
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
