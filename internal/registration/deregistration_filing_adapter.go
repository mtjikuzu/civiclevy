package registration

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// QueueFinalPeriodInstruction records the truncate/final-return instruction
// inside tx and remembers it for local inspection. The deterministic reference
// and the case/instruction unique key make replays idempotent.
func (a *LocalSuspensionFilingAdapter) QueueFinalPeriodInstruction(ctx context.Context, tx pgx.Tx,
	instruction FilingFinalPeriodInstruction) error {
	if tx == nil {
		return fmt.Errorf("record filing final-period instruction: transaction unavailable")
	}
	if instruction.Reference == "" || instruction.CaseReference == "" ||
		instruction.Taxpayer == "" || instruction.EffectiveDate == "" {
		return fmt.Errorf("record filing final-period instruction: missing required field")
	}
	if instruction.Instruction == "" {
		instruction.Instruction = FilingInstructionTruncate
	}
	if instruction.Instruction != FilingInstructionTruncate {
		return fmt.Errorf("record filing final-period instruction: invalid instruction %q", instruction.Instruction)
	}
	if instruction.Targets == nil {
		instruction.Targets = []FilingPeriodTarget{}
	}
	payload, err := json.Marshal(instruction)
	if err != nil {
		return fmt.Errorf("encode filing final-period instruction: %w", err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO deregistration_filing_instruction
		 (reference, case_ref, taxpayer, instruction, payload, created_at)
		 VALUES ($1, $2, $3, $4, $5, $6)
		 ON CONFLICT (reference) DO NOTHING`,
		instruction.Reference, instruction.CaseReference, instruction.Taxpayer,
		instruction.Instruction, payload, instruction.CreatedAt.UTC(),
	); err != nil {
		return fmt.Errorf("record filing final-period instruction: %w", err)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, existing := range a.finalPeriods {
		if existing.Reference == instruction.Reference {
			return nil
		}
	}
	a.finalPeriods = append(a.finalPeriods, instruction)
	return nil
}

// QueueRestoreInstruction records the restoration instruction inside tx and
// remembers it for local inspection, deduplicating replays by reference.
func (a *LocalSuspensionFilingAdapter) QueueRestoreInstruction(ctx context.Context, tx pgx.Tx,
	instruction FilingRestoreInstruction) error {
	if tx == nil {
		return fmt.Errorf("record filing restore instruction: transaction unavailable")
	}
	if instruction.Reference == "" || instruction.CaseReference == "" || instruction.Taxpayer == "" {
		return fmt.Errorf("record filing restore instruction: missing required field")
	}
	if instruction.Instruction == "" {
		instruction.Instruction = FilingInstructionRestore
	}
	if instruction.Instruction != FilingInstructionRestore {
		return fmt.Errorf("record filing restore instruction: invalid instruction %q", instruction.Instruction)
	}
	if instruction.Targets == nil {
		instruction.Targets = []FilingRestoreTarget{}
	}
	payload, err := json.Marshal(instruction)
	if err != nil {
		return fmt.Errorf("encode filing restore instruction: %w", err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO deregistration_filing_instruction
		 (reference, case_ref, taxpayer, instruction, payload, created_at)
		 VALUES ($1, $2, $3, $4, $5, $6)
		 ON CONFLICT (reference) DO NOTHING`,
		instruction.Reference, instruction.CaseReference, instruction.Taxpayer,
		instruction.Instruction, payload, instruction.CreatedAt.UTC(),
	); err != nil {
		return fmt.Errorf("record filing restore instruction: %w", err)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, existing := range a.restores {
		if existing.Reference == instruction.Reference {
			return nil
		}
	}
	a.restores = append(a.restores, instruction)
	return nil
}

// FinalPeriodInstructions returns recorded final-period instructions in
// insertion order.
func (a *LocalSuspensionFilingAdapter) FinalPeriodInstructions() []FilingFinalPeriodInstruction {
	a.mu.RLock()
	defer a.mu.RUnlock()
	out := make([]FilingFinalPeriodInstruction, len(a.finalPeriods))
	for i, instruction := range a.finalPeriods {
		instruction.Targets = append([]FilingPeriodTarget(nil), instruction.Targets...)
		out[i] = instruction
	}
	return out
}

// RestoreInstructions returns recorded restoration instructions in insertion
// order.
func (a *LocalSuspensionFilingAdapter) RestoreInstructions() []FilingRestoreInstruction {
	a.mu.RLock()
	defer a.mu.RUnlock()
	out := make([]FilingRestoreInstruction, len(a.restores))
	copy(out, a.restores)
	return out
}
