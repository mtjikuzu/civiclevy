package registration

import (
	"context"
	"encoding/json"
	"errors"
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

func recordCompulsoryApplicationApproval(ctx context.Context, tx pgx.Tx, reference string,
	actor domain.PrincipalID, now time.Time) error {
	tag, err := tx.Exec(ctx,
		`UPDATE party_application
		 SET compulsory_approved_by = $2, compulsory_approved_at = $3, updated_at = $3
		 WHERE reference = $1 AND compulsory = true AND compulsory_approved_by = ''`,
		reference, string(actor), now,
	)
	if err != nil {
		return fmt.Errorf("record compulsory application approval: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return ErrStateConflict
	}
	return nil
}

func setTypeRegistrationApproval(ctx context.Context, tx pgx.Tx, reference, actor string,
	approvedAt *time.Time) error {
	tag, err := tx.Exec(ctx,
		`UPDATE type_registration
		 SET approved_by = $2, approved_at = $3
		 WHERE reference = $1 AND compulsory = true AND approved_by = ''
		   AND state IN ('approved', 'active')`,
		reference, actor, approvedAt,
	)
	if err != nil {
		return fmt.Errorf("record compulsory type approval: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return ErrStateConflict
	}
	return nil
}

func mergeHistoryMetadata(base, extra map[string]any) map[string]any {
	if len(base) == 0 && len(extra) == 0 {
		return nil
	}
	out := make(map[string]any, len(base)+len(extra))
	for key, value := range base {
		out[key] = value
	}
	for key, value := range extra {
		out[key] = value
	}
	return out
}

func (s *Service) applyCompulsoryTypeApprovalEffects(ctx context.Context, tx pgx.Tx,
	data typeActionContext, actor domain.PrincipalID, requestID, effectiveStart string, now time.Time) error {
	if data.reg.Compulsory == nil {
		return nil
	}
	recipient := data.partyInfo.Owner
	if recipient == "" {
		recipient = data.taxpayer.Reference
	}
	if _, err := outbox.AppendCompulsoryRegistrationNotice(ctx, tx, outbox.CompulsoryRegistrationNotice{
		Request: data.reg.Reference, Registration: data.reg.Reference,
		Taxpayer: data.taxpayer.Reference, Owner: data.partyInfo.Owner,
		Recipient: recipient, TaxType: data.reg.Type, Outcome: data.reg.State,
		EffectiveDate: effectiveStart, Source: data.reg.Compulsory.Source,
		EvidenceReference: data.reg.Compulsory.EvidenceReference,
		Actor:             string(actor), Office: officeOr(data.partyInfo.Office, fallbackOffice),
		RequestID: requestID, Time: now,
	}); err != nil {
		return err
	}
	if _, err := outbox.AppendFilingRegistrationStart(ctx, tx, outbox.FilingRegistrationStartNotice{
		Application: data.reg.SourceApplication, Registration: data.reg.Reference,
		Taxpayer: data.taxpayer.Reference, TaxType: data.reg.Type,
		EffectiveDate: effectiveStart, Source: data.reg.Compulsory.Source,
		Actor: string(actor), Office: officeOr(data.partyInfo.Office, fallbackOffice),
		RequestID: requestID, Time: now,
	}); err != nil {
		return err
	}
	return nil
}

// FilingRegistrationInstruction is one approved statutory start recorded by
// the local Filing consumer.
type FilingRegistrationInstruction struct {
	Reference     string    `json:"reference"`
	EventID       string    `json:"event_id"`
	Application   string    `json:"application,omitempty"`
	Registration  string    `json:"registration"`
	Taxpayer      string    `json:"taxpayer"`
	TaxType       string    `json:"tax_type"`
	EffectiveDate string    `json:"effective_date"`
	AppliedAt     time.Time `json:"applied_at"`
}

// FilingRegistrationConsumer records approved statutory registration starts
// at most once per registration and event.
type FilingRegistrationConsumer struct {
	store    *store.Store
	receiver *delivery.LocalReceiver
}

// NewFilingRegistrationConsumer builds the local Filing consumer for
// compulsory registration start events.
func NewFilingRegistrationConsumer(st *store.Store, c clock.Clock) *FilingRegistrationConsumer {
	if c == nil {
		c = clock.RealClock{}
	}
	consumer := &FilingRegistrationConsumer{store: st}
	consumer.receiver = delivery.NewLocalReceiver(st, c,
		delivery.WithReceiverName(outbound.DestinationFiling),
		delivery.WithApply(func(ctx context.Context, tx pgx.Tx, _ string, event outbox.Event) error {
			instruction, err := registrationInstructionFromEvent(event)
			if err != nil {
				return err
			}
			return recordFilingRegistrationInstruction(ctx, tx, instruction)
		}),
	)
	return consumer
}

func registrationInstructionFromEvent(event outbox.Event) (FilingRegistrationInstruction, error) {
	start, err := outbox.ReadFilingRegistrationStart(event)
	if err != nil {
		return FilingRegistrationInstruction{}, err
	}
	return FilingRegistrationInstruction{
		Reference:     registrationFilingReference(start.Registration),
		EventID:       start.EventID,
		Application:   start.Application,
		Registration:  start.Registration,
		Taxpayer:      start.Taxpayer,
		TaxType:       start.TaxType,
		EffectiveDate: start.EffectiveDate,
		AppliedAt:     start.Time,
	}, nil
}

func registrationFilingReference(registration string) string {
	return registration + "-filing-start"
}

func recordFilingRegistrationInstruction(ctx context.Context, tx pgx.Tx,
	instruction FilingRegistrationInstruction) error {
	if tx == nil {
		return fmt.Errorf("record filing registration instruction: transaction unavailable")
	}
	if instruction.Reference == "" || instruction.EventID == "" || instruction.Registration == "" ||
		instruction.Taxpayer == "" || instruction.TaxType == "" || instruction.EffectiveDate == "" {
		return fmt.Errorf("record filing registration instruction: missing required field")
	}
	day, err := parseDay(instruction.EffectiveDate)
	if err != nil {
		return fmt.Errorf("record filing registration instruction: %w", err)
	}
	payload, err := json.Marshal(instruction)
	if err != nil {
		return fmt.Errorf("encode filing registration instruction: %w", err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO filing_registration_start
		 (reference, event_id, application, registration, taxpayer, tax_type,
		  effective_date, payload, applied_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		 ON CONFLICT DO NOTHING`,
		instruction.Reference, instruction.EventID, instruction.Application,
		instruction.Registration, instruction.Taxpayer, instruction.TaxType,
		day, payload, instruction.AppliedAt.UTC(),
	); err != nil {
		return fmt.Errorf("record filing registration instruction: %w", err)
	}
	return nil
}

// Receive validates and applies one Filing start-date delivery at most once.
func (c *FilingRegistrationConsumer) Receive(ctx context.Context, destination string, event outbox.Event) error {
	if destination != "" && destination != outbound.DestinationFiling {
		return fmt.Errorf("filing consumer received delivery for destination %q", destination)
	}
	if _, err := registrationInstructionFromEvent(event); err != nil {
		return err
	}
	return c.receiver.Receive(ctx, outbound.DestinationFiling, event)
}

// Instructions returns the recorded approved start dates in insertion order.
func (c *FilingRegistrationConsumer) Instructions(ctx context.Context) ([]FilingRegistrationInstruction, error) {
	if c.store == nil {
		return nil, fmt.Errorf("list filing registration instructions: store unavailable")
	}
	rows, err := c.store.Query(ctx,
		`SELECT reference, event_id, application, registration, taxpayer, tax_type,
		        to_char(effective_date, 'YYYY-MM-DD'), applied_at
		 FROM filing_registration_start
		 ORDER BY applied_at, reference`,
	)
	if err != nil {
		return nil, fmt.Errorf("list filing registration instructions: %w", err)
	}
	defer rows.Close()
	out := make([]FilingRegistrationInstruction, 0)
	for rows.Next() {
		var instruction FilingRegistrationInstruction
		if err := rows.Scan(&instruction.Reference, &instruction.EventID,
			&instruction.Application, &instruction.Registration, &instruction.Taxpayer,
			&instruction.TaxType, &instruction.EffectiveDate, &instruction.AppliedAt); err != nil {
			return nil, fmt.Errorf("scan filing registration instruction: %w", err)
		}
		instruction.AppliedAt = instruction.AppliedAt.UTC()
		out = append(out, instruction)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate filing registration instructions: %w", err)
	}
	return out, nil
}

var _ = errors.Is
