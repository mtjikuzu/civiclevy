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
	"github.com/mtjikuzu/civiclevy/internal/outbound"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// ErrStaleFilingResumption rejects a resumption instruction whose effective
// period is earlier than the newest applied period for the same registration and
// was not already applied. Exact replays of an applied period are ignored.
var ErrStaleFilingResumption = errors.New("stale filing resumption")

// FilingResumptionOutcome reports whether a projection apply inserted a new
// schedule entry or ignored an already-applied period.
type FilingResumptionOutcome string

const (
	// FilingResumptionApplied inserted one new period entry.
	FilingResumptionApplied FilingResumptionOutcome = "applied"
	// FilingResumptionDuplicate ignored an exact period replay.
	FilingResumptionDuplicate FilingResumptionOutcome = "duplicate"
)

// FilingScheduleEntry is one local Filing schedule projection entry keyed by
// registration and monthly period.
type FilingScheduleEntry struct {
	TaxType       string    `json:"tax_type"`
	Period        string    `json:"period"`
	PeriodStart   string    `json:"period_start"`
	EffectiveDate string    `json:"effective_date"`
	Registration  string    `json:"registration"`
	EventID       string    `json:"event_id"`
	AppliedAt     time.Time `json:"applied_at"`
}

// filingSchedulePeriod maps an effective date to its monthly projection period
// and the first day of that month.
func filingSchedulePeriod(effectiveDate string) (string, time.Time, error) {
	if !validDay(effectiveDate) {
		return "", time.Time{}, fmt.Errorf("invalid filing resumption effective date %q", effectiveDate)
	}
	parsed, err := parseDay(effectiveDate)
	if err != nil {
		return "", time.Time{}, err
	}
	start := time.Date(parsed.Year(), parsed.Month(), 1, 0, 0, 0, 0, time.UTC)
	return start.Format("2006-01"), start, nil
}

// filingScheduleState serializes projection changes for one registration and
// reports whether the period already exists and the latest projected period.
func filingScheduleState(ctx context.Context, tx pgx.Tx, registration, period string) (bool, string, error) {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1)::bigint)`, registration); err != nil {
		return false, "", fmt.Errorf("lock filing schedule projection: %w", err)
	}
	var existing bool
	if err := tx.QueryRow(ctx,
		`SELECT EXISTS (
		   SELECT 1 FROM filing_schedule_projection WHERE registration = $1 AND period = $2
		 )`, registration, period,
	).Scan(&existing); err != nil {
		return false, "", fmt.Errorf("check existing filing schedule period: %w", err)
	}
	if existing {
		return true, "", nil
	}
	var latest string
	err := tx.QueryRow(ctx,
		`SELECT period FROM filing_schedule_projection
		 WHERE registration = $1
		 ORDER BY period DESC LIMIT 1`, registration,
	).Scan(&latest)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, "", fmt.Errorf("read latest filing schedule period: %w", err)
	}
	return false, latest, nil
}

func recordFilingScheduleEntry(ctx context.Context, tx pgx.Tx, entry FilingScheduleEntry,
	periodStart time.Time) (FilingResumptionOutcome, error) {
	payload, err := json.Marshal(entry)
	if err != nil {
		return "", fmt.Errorf("encode filing schedule entry: %w", err)
	}
	tag, err := tx.Exec(ctx,
		`INSERT INTO filing_schedule_projection
		 (tax_type, period, period_start, effective_date, registration, event_id, payload, applied_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		 ON CONFLICT (registration, period) DO NOTHING`,
		entry.TaxType, entry.Period, periodStart, entry.EffectiveDate,
		entry.Registration, entry.EventID, payload, entry.AppliedAt,
	)
	if err != nil {
		return "", fmt.Errorf("record filing schedule entry: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return FilingResumptionDuplicate, nil
	}
	return FilingResumptionApplied, nil
}

// applyFilingResumption applies one approved resumption to the local Filing
// schedule projection inside tx. A period already present is idempotently
// ignored; a new period earlier than the latest applied period is rejected as
// stale without altering the projection.
func applyFilingResumption(ctx context.Context, tx pgx.Tx, resumption outbox.FilingResumption,
	now time.Time) (FilingResumptionOutcome, error) {
	if tx == nil {
		return "", fmt.Errorf("apply filing resumption: transaction unavailable")
	}
	if resumption.EventID == "" || resumption.Registration == "" || resumption.TaxType == "" {
		return "", fmt.Errorf("apply filing resumption: missing required field")
	}
	period, periodStart, err := filingSchedulePeriod(resumption.EffectiveDate)
	if err != nil {
		return "", fmt.Errorf("apply filing resumption: %w", err)
	}
	existing, latest, err := filingScheduleState(ctx, tx, resumption.Registration, period)
	if err != nil {
		return "", fmt.Errorf("apply filing resumption: %w", err)
	}
	if existing {
		return FilingResumptionDuplicate, nil
	}
	if latest != "" && period < latest {
		return "", fmt.Errorf("%w: %s period %s precedes %s",
			ErrStaleFilingResumption, resumption.TaxType, period, latest)
	}
	entry := FilingScheduleEntry{
		TaxType:       resumption.TaxType,
		Period:        period,
		PeriodStart:   periodStart.Format("2006-01-02"),
		EffectiveDate: resumption.EffectiveDate,
		Registration:  resumption.Registration,
		EventID:       resumption.EventID,
		AppliedAt:     now.UTC(),
	}
	return recordFilingScheduleEntry(ctx, tx, entry, periodStart)
}

// FilingResumptionConsumer is the local Filing consumer for approved filing
// resumption events. It deduplicates deliveries through the durable receiver
// and projects one schedule entry per (registration, period).
type FilingResumptionConsumer struct {
	store    *store.Store
	clock    clock.Clock
	receiver *delivery.LocalReceiver
}

// NewFilingResumptionConsumer builds the local Filing resumption consumer
// backed by st and c.
func NewFilingResumptionConsumer(st *store.Store, c clock.Clock) *FilingResumptionConsumer {
	if c == nil {
		c = clock.RealClock{}
	}
	consumer := &FilingResumptionConsumer{store: st, clock: c}
	consumer.receiver = delivery.NewLocalReceiver(st, c,
		delivery.WithReceiverName(outbound.DestinationFiling),
		delivery.WithApply(func(ctx context.Context, tx pgx.Tx, _ string, event outbox.Event) error {
			resumption, err := outbox.ReadFilingResumption(event)
			if err != nil {
				return err
			}
			_, err = applyFilingResumption(ctx, tx, resumption, c.Now().UTC())
			return err
		}),
	)
	return consumer
}

// Receive validates and applies one filing resumption delivery at most once.
// A stale resumption returns an error wrapping ErrStaleFilingResumption.
func (c *FilingResumptionConsumer) Receive(ctx context.Context, destination string, event outbox.Event) error {
	if destination != "" && destination != outbound.DestinationFiling {
		return fmt.Errorf("filing consumer received delivery for destination %q", destination)
	}
	if _, err := outbox.ReadFilingResumption(event); err != nil {
		return err
	}
	return c.receiver.Receive(ctx, outbound.DestinationFiling, event)
}

// Entries returns the projected schedule entries for taxType in period order,
// or every entry when taxType is empty.
func (c *FilingResumptionConsumer) Entries(ctx context.Context, taxType string) ([]FilingScheduleEntry, error) {
	if c.store == nil {
		return nil, fmt.Errorf("list filing schedule entries: store unavailable")
	}
	query := `SELECT tax_type, period,
	                 to_char(period_start, 'YYYY-MM-DD'),
	                 to_char(effective_date, 'YYYY-MM-DD'),
	                 registration, event_id, applied_at
	          FROM filing_schedule_projection`
	args := make([]any, 0, 1)
	if taxType != "" {
		query += ` WHERE tax_type = $1`
		args = append(args, taxType)
	}
	query += ` ORDER BY tax_type, period, registration`
	rows, err := c.store.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list filing schedule entries: %w", err)
	}
	defer rows.Close()
	out := make([]FilingScheduleEntry, 0)
	for rows.Next() {
		var entry FilingScheduleEntry
		if err := rows.Scan(
			&entry.TaxType, &entry.Period, &entry.PeriodStart, &entry.EffectiveDate,
			&entry.Registration, &entry.EventID, &entry.AppliedAt,
		); err != nil {
			return nil, fmt.Errorf("scan filing schedule entry: %w", err)
		}
		entry.AppliedAt = entry.AppliedAt.UTC()
		out = append(out, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate filing schedule entries: %w", err)
	}
	return out, nil
}
