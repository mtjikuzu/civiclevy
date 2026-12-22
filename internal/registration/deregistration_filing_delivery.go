package registration

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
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
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.received[ref] != 0 {
		return nil
	}
	if a.received == nil {
		a.received = make(map[string]int)
	}
	if kind == FilingInstructionRestore {
		var in FilingRestoreInstruction
		if err := json.Unmarshal(payload, &in); err != nil {
			return err
		}
		a.restores = append(a.restores, in)
	} else {
		var in FilingFinalPeriodInstruction
		if err := json.Unmarshal(payload, &in); err != nil {
			return err
		}
		if err := s.prepareFinalPeriods(ctx, in); err != nil {
			return err
		}
		a.finalPeriods = append(a.finalPeriods, in)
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
