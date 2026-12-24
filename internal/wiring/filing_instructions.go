package wiring

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/registration"
)

// simulatedFilingInstructions is the simulated adapter bridge forwards through.
type simulatedFilingInstructions interface {
	UnpostedReturns(ctx context.Context, query registration.UnpostedReturnsQuery) ([]registration.UnpostedReturn, error)
	PauseTaxType(ctx context.Context, tx pgx.Tx, instruction registration.FilingPauseInstruction) error
	QueueFinalPeriodInstruction(ctx context.Context, tx pgx.Tx, instruction registration.FilingFinalPeriodInstruction) error
	QueueRestoreInstruction(ctx context.Context, tx pgx.Tx, instruction registration.FilingRestoreInstruction) error
	ReceiveRestoreInstruction(reference string, instruction registration.FilingRestoreInstruction)
	ReceiveFinalPeriodInstruction(ctx context.Context, reference string,
		instruction registration.FilingFinalPeriodInstruction,
		prepare func(context.Context, registration.FilingFinalPeriodInstruction) error) error
}

type filingInstructionSink interface {
	Receive(ctx context.Context, destination string, event filing.Event) error
}

// filingInstructionBridge keeps the simulated suspension adapter's behaviour
// and forwards each delivered registry instruction to real Filing's shadow
// comparison receiver.
type filingInstructionBridge struct {
	sim        simulatedFilingInstructions
	comparison filingInstructionSink
}

func newFilingInstructionBridge(sim simulatedFilingInstructions,
	comparison filingInstructionSink,
) *filingInstructionBridge {
	return &filingInstructionBridge{sim: sim, comparison: comparison}
}

func (b *filingInstructionBridge) UnpostedReturns(ctx context.Context,
	query registration.UnpostedReturnsQuery,
) ([]registration.UnpostedReturn, error) {
	return b.sim.UnpostedReturns(ctx, query)
}

func (b *filingInstructionBridge) PauseTaxType(ctx context.Context, tx pgx.Tx,
	instruction registration.FilingPauseInstruction,
) error {
	if err := b.sim.PauseTaxType(ctx, tx, instruction); err != nil {
		return err
	}
	return b.deliver(ctx, filing.EventTypePause, instruction.Reference, instruction.Registration,
		instruction.CreatedAt, instruction)
}

func (b *filingInstructionBridge) QueueFinalPeriodInstruction(ctx context.Context, tx pgx.Tx,
	instruction registration.FilingFinalPeriodInstruction,
) error {
	return b.sim.QueueFinalPeriodInstruction(ctx, tx, instruction)
}

func (b *filingInstructionBridge) QueueRestoreInstruction(ctx context.Context, tx pgx.Tx,
	instruction registration.FilingRestoreInstruction,
) error {
	return b.sim.QueueRestoreInstruction(ctx, tx, instruction)
}

func (b *filingInstructionBridge) ReceiveRestoreInstruction(reference string,
	instruction registration.FilingRestoreInstruction,
) {
	b.sim.ReceiveRestoreInstruction(reference, instruction)
	if b.comparison == nil || len(instruction.Targets) == 0 {
		return
	}
	_ = b.deliver(context.Background(), filing.EventTypeRestore, reference,
		instruction.Targets[0].Registration, instruction.CreatedAt, instruction)
}

func (b *filingInstructionBridge) ReceiveFinalPeriodInstruction(ctx context.Context, reference string,
	instruction registration.FilingFinalPeriodInstruction,
	prepare func(context.Context, registration.FilingFinalPeriodInstruction) error,
) error {
	if err := b.sim.ReceiveFinalPeriodInstruction(ctx, reference, instruction, prepare); err != nil {
		return err
	}
	registrationRef := ""
	if len(instruction.Targets) > 0 {
		registrationRef = instruction.Targets[0].Registration
	}
	return b.deliver(ctx, filing.EventTypeTruncate, reference, registrationRef,
		instruction.CreatedAt, instruction)
}

func (b *filingInstructionBridge) deliver(ctx context.Context, eventType, reference, subject string,
	at time.Time, payload any,
) error {
	if b.comparison == nil {
		return nil
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode filing instruction %s: %w", reference, err)
	}
	event := filing.Event{
		ID: reference, Source: "urn:civiclevy:registry", Type: eventType,
		Subject: subject, Time: at, Data: data,
	}
	if err := b.comparison.Receive(ctx, filing.Destination, event); err != nil {
		return fmt.Errorf("deliver filing instruction %s: %w", reference, err)
	}
	return nil
}
