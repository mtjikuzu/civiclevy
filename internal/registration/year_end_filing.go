package registration

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/outbound"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// FilingInstructionYearEndStub is the instruction kind for a transitional stub
// period generated when an approved financial year end changes.
const FilingInstructionYearEndStub = "stub_period"

// FilingYearEndInstruction is the transitional period instruction produced for
// Filing from one approved year end change event.
type FilingYearEndInstruction struct {
	domain.PayloadSchema
	Reference        string    `json:"reference"`
	EventID          string    `json:"event_id"`
	Amendment        string    `json:"amendment"`
	Taxpayer         string    `json:"taxpayer"`
	PreviousYearEnd  string    `json:"previous_year_end"`
	NewYearEnd       string    `json:"new_year_end"`
	TaxpayerRevision int       `json:"taxpayer_revision"`
	Instruction      string    `json:"instruction"`
	CreatedAt        time.Time `json:"created_at"`

	YearEndPeriod *domain.YearEndPeriod `json:"transitional_period,omitempty"`
}

func yearEndFilingReference(amendment string) string {
	return amendment + "-filing-stub-period"
}

func yearEndInstructionFromEvent(event outbox.Event) (FilingYearEndInstruction, error) {
	change, err := outbox.ReadYearEndChange(event)
	if err != nil {
		return FilingYearEndInstruction{}, err
	}
	return FilingYearEndInstruction{
		PayloadSchema:    domain.VersionOne("StubPeriod"),
		Reference:        yearEndFilingReference(change.Amendment),
		EventID:          change.EventID,
		Amendment:        change.Amendment,
		Taxpayer:         change.Taxpayer,
		PreviousYearEnd:  change.PreviousYearEnd,
		NewYearEnd:       change.NewYearEnd,
		YearEndPeriod:    change.YearEndPeriod,
		TaxpayerRevision: change.TaxpayerRevision,
		Instruction:      FilingInstructionYearEndStub,
		CreatedAt:        change.Time,
	}, nil
}

func recordYearEndFilingInstruction(ctx context.Context, tx pgx.Tx, instruction FilingYearEndInstruction) error {
	if tx == nil {
		return fmt.Errorf("record filing year end instruction: transaction unavailable")
	}
	if instruction.Reference == "" || instruction.EventID == "" || instruction.Amendment == "" ||
		instruction.Taxpayer == "" || instruction.PreviousYearEnd == "" ||
		instruction.NewYearEnd == "" || instruction.TaxpayerRevision < 1 {
		return fmt.Errorf("record filing year end instruction: missing required field")
	}
	if instruction.Instruction == "" {
		instruction.Instruction = FilingInstructionYearEndStub
	}
	if instruction.Instruction != FilingInstructionYearEndStub {
		return fmt.Errorf("record filing year end instruction: invalid instruction %q", instruction.Instruction)
	}
	payload, err := json.Marshal(instruction)
	if err != nil {
		return fmt.Errorf("encode filing year end instruction: %w", err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO year_end_filing_instruction
		 (reference, event_id, amendment, taxpayer, previous_year_end, new_year_end,
		  taxpayer_revision, instruction, payload, created_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		 ON CONFLICT DO NOTHING`,
		instruction.Reference, instruction.EventID, instruction.Amendment, instruction.Taxpayer,
		instruction.PreviousYearEnd, instruction.NewYearEnd, instruction.TaxpayerRevision,
		instruction.Instruction, payload, instruction.CreatedAt.UTC(),
	); err != nil {
		return fmt.Errorf("record filing year end instruction: %w", err)
	}
	return nil
}

// YearEndFilingConsumer is the local Filing consumer for approved year end
// change events. It deduplicates deliveries through the durable receiver and
// stores one deterministic transitional stub-period instruction per event.
type YearEndFilingConsumer struct {
	store    *store.Store
	receiver *delivery.LocalReceiver
}

// NewYearEndFilingConsumer builds the local Filing consumer backed by st.
func NewYearEndFilingConsumer(st *store.Store, c clock.Clock) *YearEndFilingConsumer {
	consumer := &YearEndFilingConsumer{store: st}
	consumer.receiver = delivery.NewLocalReceiver(st, c,
		delivery.WithReceiverName(outbound.DestinationFiling),
		delivery.WithApply(func(ctx context.Context, tx pgx.Tx, _ string, event outbox.Event) error {
			instruction, err := yearEndInstructionFromEvent(event)
			if err != nil {
				return err
			}
			return recordYearEndFilingInstruction(ctx, tx, instruction)
		}),
	)
	return consumer
}

// Receive validates and applies one year end change delivery at most once.
func (c *YearEndFilingConsumer) Receive(ctx context.Context, destination string, event outbox.Event) error {
	if destination != "" && destination != outbound.DestinationFiling {
		return fmt.Errorf("filing consumer received delivery for destination %q", destination)
	}
	if _, err := yearEndInstructionFromEvent(event); err != nil {
		return err
	}
	return c.receiver.Receive(ctx, outbound.DestinationFiling, event)
}

// Instructions returns the recorded transitional instructions in insertion
// order.
func (c *YearEndFilingConsumer) Instructions(ctx context.Context) ([]FilingYearEndInstruction, error) {
	if c.store == nil {
		return nil, fmt.Errorf("list filing year end instructions: store unavailable")
	}
	rows, err := c.store.Query(ctx,
		`SELECT reference, event_id, amendment, taxpayer, previous_year_end, new_year_end,
		        taxpayer_revision, instruction, created_at, payload->'transitional_period', payload
		 FROM year_end_filing_instruction
		 ORDER BY created_at, reference`,
	)
	if err != nil {
		return nil, fmt.Errorf("list filing year end instructions: %w", err)
	}
	defer rows.Close()
	out := make([]FilingYearEndInstruction, 0)
	for rows.Next() {
		var instruction FilingYearEndInstruction
		if err := rows.Scan(
			&instruction.Reference, &instruction.EventID, &instruction.Amendment, &instruction.Taxpayer,
			&instruction.PreviousYearEnd, &instruction.NewYearEnd, &instruction.TaxpayerRevision,
			&instruction.Instruction, &instruction.CreatedAt, &instruction.YearEndPeriod, &instruction.PayloadSchema,
		); err != nil {
			return nil, fmt.Errorf("scan filing year end instruction: %w", err)
		}
		instruction.CreatedAt = instruction.CreatedAt.UTC()
		out = append(out, instruction)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate filing year end instructions: %w", err)
	}
	return out, nil
}
