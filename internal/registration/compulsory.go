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
		return domain.NewConflict(domain.ReasonCompulsoryStateRefused, "/compulsory_registration", "compulsory application approval was already recorded")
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
		return domain.NewConflict(domain.ReasonCompulsoryStateRefused, "/compulsory_registration", "compulsory type approval was already recorded")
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
		EvidenceReference: data.reg.Compulsory.EvidenceReference, TIN: data.taxpayer.TIN,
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
	domain.PayloadSchema
	FilingCadence   string    `json:"filing_cadence,omitempty"`
	FiscalYearStart string    `json:"fiscal_year_start,omitempty"`
	Reference       string    `json:"reference"`
	EventID         string    `json:"event_id"`
	Application     string    `json:"application,omitempty"`
	Registration    string    `json:"registration"`
	Taxpayer        string    `json:"taxpayer"`
	TaxType         string    `json:"tax_type"`
	EffectiveDate   string    `json:"effective_date"`
	TIN             string    `json:"tin,omitempty"`
	AppliedAt       time.Time `json:"applied_at"`
}

// FilingBackPeriod is one monthly period projected by the simulated Filing
// recipient from an approved compulsory statutory start.
type FilingBackPeriod struct {
	Registration  string    `json:"registration"`
	Period        string    `json:"period"`
	TaxType       string    `json:"tax_type"`
	Taxpayer      string    `json:"taxpayer"`
	TIN           string    `json:"tin,omitempty"`
	PeriodStart   string    `json:"period_start"`
	PeriodEnd     string    `json:"period_end"`
	EffectiveDate string    `json:"effective_date"`
	EventID       string    `json:"event_id"`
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
		PayloadSchema:   domain.VersionOne("FilingRegistrationInstruction"),
		Reference:       registrationFilingReference(start.Registration),
		EventID:         start.EventID,
		Application:     start.Application,
		Registration:    start.Registration,
		Taxpayer:        start.Taxpayer,
		TaxType:         start.TaxType,
		EffectiveDate:   start.EffectiveDate,
		FilingCadence:   start.FilingCadence,
		FiscalYearStart: start.FiscalYearStart,
		TIN:             start.TIN,
		AppliedAt:       start.Time,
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
		  effective_date, tin, payload, applied_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		 ON CONFLICT DO NOTHING`,
		instruction.Reference, instruction.EventID, instruction.Application,
		instruction.Registration, instruction.Taxpayer, instruction.TaxType,
		day, instruction.TIN, payload, instruction.AppliedAt.UTC(),
	); err != nil {
		return fmt.Errorf("record filing registration instruction: %w", err)
	}
	// An income start identifies a fiscal year, not a monthly cadence.
	if instruction.FiscalYearStart != "" {
		return nil
	}
	return recordBackPeriods(ctx, tx, instruction, day)
}

func recordBackPeriods(ctx context.Context, tx pgx.Tx, instruction FilingRegistrationInstruction, day time.Time) error {
	periods, err := backPeriodsForStart(instruction, day)
	if err != nil {
		return err
	}
	for _, period := range periods {
		periodPayload, marshalErr := json.Marshal(period)
		if marshalErr != nil {
			return fmt.Errorf("encode filing back period: %w", marshalErr)
		}
		if _, execErr := tx.Exec(ctx,
			`INSERT INTO filing_back_period
			 (registration, period, tax_type, taxpayer, tin, period_start, period_end,
			  effective_date, event_id, payload, applied_at)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
			 ON CONFLICT (registration, period) DO NOTHING`,
			period.Registration, period.Period, period.TaxType, period.Taxpayer, period.TIN,
			period.PeriodStart, period.PeriodEnd, day, period.EventID, periodPayload,
			period.AppliedAt.UTC(),
		); execErr != nil {
			return fmt.Errorf("record filing back period: %w", execErr)
		}
	}
	return nil
}

// backPeriodsForStart projects one monthly period per month from the statutory
// start through the month the instruction was applied. No period precedes the
// configured statutory start date.
func backPeriodsForStart(instruction FilingRegistrationInstruction, start time.Time) ([]FilingBackPeriod, error) {
	if instruction.AppliedAt.IsZero() {
		return nil, fmt.Errorf("project filing back periods: missing applied time")
	}
	applied := instruction.AppliedAt.UTC()
	if applied.Before(start) {
		return nil, fmt.Errorf("project filing back periods: applied time precedes effective date")
	}
	first := time.Date(start.Year(), start.Month(), 1, 0, 0, 0, 0, time.UTC)
	last := time.Date(applied.Year(), applied.Month(), 1, 0, 0, 0, 0, time.UTC)
	periods := make([]FilingBackPeriod, 0)
	for month := first; !month.After(last); month = month.AddDate(0, 1, 0) {
		periodStart := month
		if month.Equal(first) && start.After(periodStart) {
			periodStart = start
		}
		periods = append(periods, FilingBackPeriod{
			Registration: instruction.Registration, Period: month.Format("2006-01"),
			TaxType: instruction.TaxType, Taxpayer: instruction.Taxpayer, TIN: instruction.TIN,
			PeriodStart:   periodStart.Format("2006-01-02"),
			PeriodEnd:     month.AddDate(0, 1, -1).Format("2006-01-02"),
			EffectiveDate: instruction.EffectiveDate,
			EventID:       instruction.EventID, AppliedAt: applied,
		})
	}
	return periods, nil
}

// BackPeriods returns the projected monthly periods for one registration in
// period order.
func (c *FilingRegistrationConsumer) BackPeriods(ctx context.Context, registration string) ([]FilingBackPeriod, error) {
	if c.store == nil {
		return nil, fmt.Errorf("list filing back periods: store unavailable")
	}
	rows, err := c.store.Query(ctx,
		`SELECT registration, period, tax_type, taxpayer, tin,
		        to_char(period_start, 'YYYY-MM-DD'), to_char(period_end, 'YYYY-MM-DD'),
		        to_char(effective_date, 'YYYY-MM-DD'), event_id, applied_at
		 FROM filing_back_period
		 WHERE registration = $1
		 ORDER BY period`, registration,
	)
	if err != nil {
		return nil, fmt.Errorf("list filing back periods: %w", err)
	}
	defer rows.Close()
	out := make([]FilingBackPeriod, 0)
	for rows.Next() {
		var period FilingBackPeriod
		if err := rows.Scan(&period.Registration, &period.Period, &period.TaxType,
			&period.Taxpayer, &period.TIN, &period.PeriodStart, &period.PeriodEnd,
			&period.EffectiveDate, &period.EventID, &period.AppliedAt); err != nil {
			return nil, fmt.Errorf("scan filing back period: %w", err)
		}
		period.AppliedAt = period.AppliedAt.UTC()
		out = append(out, period)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate filing back periods: %w", err)
	}
	return out, nil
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
		        to_char(effective_date, 'YYYY-MM-DD'), tin, applied_at, COALESCE(payload->>'fiscal_year_start',''), COALESCE(payload->>'filing_cadence',''), payload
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
			&instruction.TaxType, &instruction.EffectiveDate, &instruction.TIN, &instruction.AppliedAt, &instruction.FiscalYearStart, &instruction.FilingCadence, &instruction.PayloadSchema); err != nil {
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
