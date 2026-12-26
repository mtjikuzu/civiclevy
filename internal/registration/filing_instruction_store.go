package registration

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const filingPauseSchema = "Pause"

// StoreFilingPauseInstruction validates and records one registry version 1
// pause instruction inside tx. The deterministic reference makes replay
// idempotent.
func StoreFilingPauseInstruction(ctx context.Context, tx pgx.Tx,
	instruction *FilingPauseInstruction,
) error {
	if instruction == nil {
		return fmt.Errorf("record filing pause instruction: missing required field")
	}
	if err := instruction.CheckSchema(filingPauseSchema); err != nil {
		return err
	}
	instruction.PayloadSchema = domain.VersionOne(filingPauseSchema)
	if tx == nil {
		return fmt.Errorf("record filing pause instruction: transaction unavailable")
	}
	if instruction.Reference == "" || instruction.CaseReference == "" ||
		instruction.Registration == "" || instruction.Taxpayer == "" || instruction.TaxType == "" {
		return fmt.Errorf("record filing pause instruction: missing required field")
	}
	if instruction.Instruction == "" {
		instruction.Instruction = "pause"
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO filing_instruction
		 (reference, case_ref, registration, taxpayer, tax_type, instruction, created_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7)
		 ON CONFLICT (reference) DO NOTHING`,
		instruction.Reference, instruction.CaseReference, instruction.Registration,
		instruction.Taxpayer, instruction.TaxType, instruction.Instruction, instruction.CreatedAt.UTC(),
	); err != nil {
		return fmt.Errorf("record filing pause instruction: %w", err)
	}
	return nil
}

// StoreFilingFinalPeriodInstruction validates and records one registry
// version 1 final-period instruction inside tx.
func StoreFilingFinalPeriodInstruction(ctx context.Context, tx pgx.Tx,
	instruction *FilingFinalPeriodInstruction,
) error {
	if instruction == nil {
		return fmt.Errorf("record filing final-period instruction: missing required field")
	}
	if err := instruction.CheckSchema(finalPeriodSchema); err != nil {
		return err
	}
	instruction.PayloadSchema = domain.VersionOne(finalPeriodSchema)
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
	return nil
}

// StoreFilingRestoreInstruction validates and records one registry version 1
// restore instruction inside tx.
func StoreFilingRestoreInstruction(ctx context.Context, tx pgx.Tx,
	instruction *FilingRestoreInstruction,
) error {
	if instruction == nil {
		return fmt.Errorf("record filing restore instruction: missing required field")
	}
	if err := instruction.CheckSchema(restoreSchema); err != nil {
		return err
	}
	instruction.PayloadSchema = domain.VersionOne(restoreSchema)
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
	return nil
}
