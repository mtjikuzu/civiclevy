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

type filingInstructionQueue interface {
	PauseTaxType(ctx context.Context, tx pgx.Tx, instruction registration.FilingPauseInstruction) error
	QueueFinalPeriodInstruction(ctx context.Context, tx pgx.Tx, instruction registration.FilingFinalPeriodInstruction) error
	QueueRestoreInstruction(ctx context.Context, tx pgx.Tx, instruction registration.FilingRestoreInstruction) error
}

type filingInstructionSink interface {
	Receive(ctx context.Context, destination string, event filing.Event) error
}

// registryFilingInstructions stores the registry's version 1 instructions in
// its own tables. The registry keeps publishing them until a later registry
// item retires the instructions.
type registryFilingInstructions struct{}

func (registryFilingInstructions) PauseTaxType(ctx context.Context, tx pgx.Tx,
	instruction registration.FilingPauseInstruction,
) error {
	return registration.StoreFilingPauseInstruction(ctx, tx, &instruction)
}

func (registryFilingInstructions) QueueFinalPeriodInstruction(ctx context.Context, tx pgx.Tx,
	instruction registration.FilingFinalPeriodInstruction,
) error {
	return registration.StoreFilingFinalPeriodInstruction(ctx, tx, &instruction)
}

func (registryFilingInstructions) QueueRestoreInstruction(ctx context.Context, tx pgx.Tx,
	instruction registration.FilingRestoreInstruction,
) error {
	return registration.StoreFilingRestoreInstruction(ctx, tx, &instruction)
}

// filingInstructionBridge records registry instructions in the registry's own
// queue and forwards each delivered instruction to Filing's shadow
// comparison receiver.
type filingInstructionBridge struct {
	queue      filingInstructionQueue
	comparison filingInstructionSink
}

func newFilingInstructionBridge(queue filingInstructionQueue,
	comparison filingInstructionSink,
) *filingInstructionBridge {
	return &filingInstructionBridge{queue: queue, comparison: comparison}
}

func (b *filingInstructionBridge) PauseTaxType(ctx context.Context, tx pgx.Tx,
	instruction registration.FilingPauseInstruction,
) error {
	if err := b.queue.PauseTaxType(ctx, tx, instruction); err != nil {
		return err
	}
	return b.deliver(ctx, filing.EventTypePause, instruction.Reference, instruction.Registration,
		instruction.CreatedAt, instruction)
}

func (b *filingInstructionBridge) QueueFinalPeriodInstruction(ctx context.Context, tx pgx.Tx,
	instruction registration.FilingFinalPeriodInstruction,
) error {
	return b.queue.QueueFinalPeriodInstruction(ctx, tx, instruction)
}

func (b *filingInstructionBridge) QueueRestoreInstruction(ctx context.Context, tx pgx.Tx,
	instruction registration.FilingRestoreInstruction,
) error {
	return b.queue.QueueRestoreInstruction(ctx, tx, instruction)
}

func (b *filingInstructionBridge) ReceiveRestoreInstruction(ctx context.Context, reference string,
	instruction registration.FilingRestoreInstruction,
) error {
	if b.comparison == nil || len(instruction.Targets) == 0 {
		return nil
	}
	return b.deliver(ctx, filing.EventTypeRestore, reference,
		instruction.Targets[0].Registration, instruction.CreatedAt, instruction)
}

func (b *filingInstructionBridge) ReceiveFinalPeriodInstruction(ctx context.Context, reference string,
	instruction registration.FilingFinalPeriodInstruction,
	prepare func(context.Context, registration.FilingFinalPeriodInstruction) error,
) error {
	if prepare != nil {
		if err := prepare(ctx, instruction); err != nil {
			return err
		}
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
