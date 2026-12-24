package filing

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/registration"
)

const (
	pauseSchema       = "Pause"
	finalPeriodSchema = "FinalPeriod"
	restoreSchema     = "Restore"
)

// LocalSuspensionFilingAdapter is the in-process local Filing adapter for
// suspension cases. It holds unposted return fixtures and records pause
// instructions both in memory and transactionally in filing_instruction.
type LocalSuspensionFilingAdapter struct {
	mu           sync.RWMutex
	returns      map[string][]registration.UnpostedReturn
	pauses       []registration.FilingPauseInstruction
	received     map[string]int // instruction reference to local delivery order
	finalPeriods []registration.FilingFinalPeriodInstruction
	restores     []registration.FilingRestoreInstruction
}

// NewLocalSuspensionFilingAdapter returns an empty local suspension filing
// adapter.
func NewLocalSuspensionFilingAdapter() *LocalSuspensionFilingAdapter {
	return &LocalSuspensionFilingAdapter{returns: make(map[string][]registration.UnpostedReturn)}
}

func unpostedKey(taxpayer, taxType string) string {
	return taxpayer + "\x00" + taxType
}

// SeedUnpostedReturn adds one unposted return fixture.
func (a *LocalSuspensionFilingAdapter) SeedUnpostedReturn(taxpayer, taxType string, item registration.UnpostedReturn) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.returns == nil {
		a.returns = make(map[string][]registration.UnpostedReturn)
	}
	if item.TaxType == "" {
		item.TaxType = taxType
	}
	key := unpostedKey(taxpayer, taxType)
	a.returns[key] = append(a.returns[key], item)
}

// MarkPosted marks a return obligation processed so later reads skip it.
func (a *LocalSuspensionFilingAdapter) MarkPosted(taxpayer, taxType, obligation string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	entries := a.returns[unpostedKey(taxpayer, taxType)]
	for i := range entries {
		if entries[i].Obligation == obligation {
			entries[i].Processed = true
		}
	}
	a.returns[unpostedKey(taxpayer, taxType)] = entries
}

// UnpostedReturns returns every unprocessed return for the queried taxpayer
// and tax type.
func (a *LocalSuspensionFilingAdapter) UnpostedReturns(_ context.Context, query registration.UnpostedReturnsQuery) ([]registration.UnpostedReturn, error) {
	if strings.TrimSpace(query.TaxType) == "" {
		return nil, fmt.Errorf("unposted returns query requires a tax type")
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	entries := a.returns[unpostedKey(query.Taxpayer, query.TaxType)]
	out := make([]registration.UnpostedReturn, 0, len(entries))
	for _, entry := range entries {
		if entry.Processed {
			continue
		}
		out = append(out, entry)
	}
	return out, nil
}

// PauseTaxType records the pause instruction inside tx and remembers it for
// local inspection.
func (a *LocalSuspensionFilingAdapter) PauseTaxType(ctx context.Context, tx pgx.Tx, instruction registration.FilingPauseInstruction) error {
	if err := instruction.CheckSchema(pauseSchema); err != nil {
		return err
	}
	instruction.PayloadSchema = domain.VersionOne(pauseSchema)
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
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, existing := range a.pauses {
		if existing.Reference == instruction.Reference {
			return nil
		}
	}
	a.pauses = append(a.pauses, instruction)
	return nil
}

// PauseInstructions returns the recorded pause instructions in insertion
// order.
func (a *LocalSuspensionFilingAdapter) PauseInstructions() []registration.FilingPauseInstruction {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return append([]registration.FilingPauseInstruction(nil), a.pauses...)
}

// QueueFinalPeriodInstruction records the truncate/final-return instruction
// inside tx. The deterministic reference
// and the case/instruction unique key make replays idempotent.
func (a *LocalSuspensionFilingAdapter) QueueFinalPeriodInstruction(ctx context.Context, tx pgx.Tx,
	instruction registration.FilingFinalPeriodInstruction) error {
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
		instruction.Instruction = registration.FilingInstructionTruncate
	}
	if instruction.Instruction != registration.FilingInstructionTruncate {
		return fmt.Errorf("record filing final-period instruction: invalid instruction %q", instruction.Instruction)
	}
	if instruction.Targets == nil {
		instruction.Targets = []registration.FilingPeriodTarget{}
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

// QueueRestoreInstruction records the restoration instruction inside tx.
func (a *LocalSuspensionFilingAdapter) QueueRestoreInstruction(ctx context.Context, tx pgx.Tx,
	instruction registration.FilingRestoreInstruction) error {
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
		instruction.Instruction = registration.FilingInstructionRestore
	}
	if instruction.Instruction != registration.FilingInstructionRestore {
		return fmt.Errorf("record filing restore instruction: invalid instruction %q", instruction.Instruction)
	}
	if instruction.Targets == nil {
		instruction.Targets = []registration.FilingRestoreTarget{}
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

// FinalPeriodInstructions returns recorded final-period instructions in
// insertion order.
func (a *LocalSuspensionFilingAdapter) FinalPeriodInstructions() []registration.FilingFinalPeriodInstruction {
	a.mu.RLock()
	defer a.mu.RUnlock()
	out := make([]registration.FilingFinalPeriodInstruction, len(a.finalPeriods))
	for i, instruction := range a.finalPeriods {
		instruction.Targets = append([]registration.FilingPeriodTarget(nil), instruction.Targets...)
		out[i] = instruction
	}
	return out
}

// RestoreInstructions returns recorded restoration instructions in insertion
// order.
func (a *LocalSuspensionFilingAdapter) RestoreInstructions() []registration.FilingRestoreInstruction {
	a.mu.RLock()
	defer a.mu.RUnlock()
	out := make([]registration.FilingRestoreInstruction, len(a.restores))
	copy(out, a.restores)
	return out
}

// ReceiveRestoreInstruction records one delivered restoration instruction
// once. Replays with the same reference leave the recorded state unchanged.
func (a *LocalSuspensionFilingAdapter) ReceiveRestoreInstruction(reference string,
	instruction registration.FilingRestoreInstruction,
) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.received[reference] != 0 {
		return
	}
	if a.received == nil {
		a.received = make(map[string]int)
	}
	a.restores = append(a.restores, instruction)
	a.received[reference] = len(a.received) + 1
}

// ReceiveFinalPeriodInstruction records one delivered final-period
// instruction once. Preparation runs before the instruction is remembered, so
// a failed preparation leaves the delivery retryable.
func (a *LocalSuspensionFilingAdapter) ReceiveFinalPeriodInstruction(ctx context.Context,
	reference string, instruction registration.FilingFinalPeriodInstruction,
	prepare func(context.Context, registration.FilingFinalPeriodInstruction) error,
) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.received[reference] != 0 {
		return nil
	}
	if a.received == nil {
		a.received = make(map[string]int)
	}
	if prepare != nil {
		if err := prepare(ctx, instruction); err != nil {
			return err
		}
	}
	a.finalPeriods = append(a.finalPeriods, instruction)
	a.received[reference] = len(a.received) + 1
	return nil
}

// DeliveryCount returns how many distinct instructions the adapter has
// received, for fixtures.
func (a *LocalSuspensionFilingAdapter) DeliveryCount() int {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return len(a.received)
}

// DeliveryOrder returns the one-based local delivery order recorded for the
// instruction reference, or zero when it has not been received.
func (a *LocalSuspensionFilingAdapter) DeliveryOrder(reference string) int {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.received[reference]
}
