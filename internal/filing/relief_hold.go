package filing

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

// CloudEvents types of the relief hold events Filing consumes from Enforcement.
const (
	enforcementEventPrefix    = "io.civiclevy.enforcement."
	EventTypeReliefHoldPlaced = enforcementEventPrefix + EventReliefHoldPlaced
	EventTypeReliefHoldLifted = enforcementEventPrefix + EventReliefHoldLifted
)

// IsReliefHoldEventType reports whether eventType is one of the relief hold
// messages Filing consumes from Enforcement.
func IsReliefHoldEventType(eventType string) bool {
	return eventType == EventTypeReliefHoldPlaced || eventType == EventTypeReliefHoldLifted
}

func isEnforcementDelivery(event Event) bool {
	return event.Source == EnforcementSource ||
		strings.HasPrefix(event.Type, enforcementEventPrefix)
}

func validateEnforcementDelivery(event Event) error {
	if event.Source != EnforcementSource {
		return malformed("relief hold event source %q is not %q", event.Source, EnforcementSource)
	}
	if event.ID == "" {
		return malformed("missing event id")
	}
	if event.Time.IsZero() {
		return malformed("missing event time")
	}
	switch event.Type {
	case EventTypeReliefHoldPlaced:
		_, err := ReadReliefHoldPlaced(event.Data)
		return err
	case EventTypeReliefHoldLifted:
		_, err := ReadReliefHoldLifted(event.Data)
		return err
	default:
		return malformed("unsupported event type %q", event.Type)
	}
}

// ReliefHoldView is one stored relief hold row in Filing's own view.
type ReliefHoldView struct {
	HoldReference         string
	RegistrationReference string
	TaxpayerReference     string
	TaxType               string
	PlacedAt              time.Time
	LiftedAt              time.Time
}

// ReliefHoldProjector applies one relief hold event inside Filing's inbox
// transaction, updating the local view and the source checkpoint together.
type ReliefHoldProjector struct{}

// NewReliefHoldProjector builds the relief hold event projector.
func NewReliefHoldProjector() *ReliefHoldProjector {
	return &ReliefHoldProjector{}
}

// Apply applies one validated Enforcement hold event inside the inbox
// transaction.
func (p *ReliefHoldProjector) Apply(ctx context.Context, tx pgx.Tx, event Event) error {
	if tx == nil {
		return errors.New("filing relief hold apply requires a transaction")
	}
	if event.Source != EnforcementSource || event.Time.IsZero() {
		return malformed("relief hold event is missing its enforcement source or event time")
	}
	switch event.Type {
	case EventTypeReliefHoldPlaced:
		payload, err := ReadReliefHoldPlaced(event.Data)
		if err != nil {
			return err
		}
		at := payload.EffectiveAt.UTC().Truncate(time.Microsecond)
		write := reliefHoldWrite{
			holdReference: payload.HoldReference, registrationReference: payload.RegistrationReference,
			taxpayerReference: payload.TaxpayerReference, taxType: payload.TaxType, placedAt: &at,
		}
		if err := upsertReliefHold(ctx, tx, write); err != nil {
			return err
		}
	case EventTypeReliefHoldLifted:
		payload, err := ReadReliefHoldLifted(event.Data)
		if err != nil {
			return err
		}
		at := payload.EffectiveAt.UTC().Truncate(time.Microsecond)
		write := reliefHoldWrite{
			holdReference: payload.HoldReference, registrationReference: payload.RegistrationReference,
			taxpayerReference: payload.TaxpayerReference, taxType: payload.TaxType, liftedAt: &at,
		}
		if err := upsertReliefHold(ctx, tx, write); err != nil {
			return err
		}
	default:
		return malformed("unsupported event type %q", event.Type)
	}
	return writeSourceCheckpoint(ctx, tx, event.Source, event.Time)
}

type reliefHoldWrite struct {
	holdReference, registrationReference, taxpayerReference, taxType string
	placedAt, liftedAt                                               *time.Time
}

func upsertReliefHold(ctx context.Context, tx pgx.Tx, write reliefHoldWrite) error {
	_, err := tx.Exec(ctx, `INSERT INTO relief_hold_view
		(hold_reference, registration_reference, taxpayer_reference, tax_type, placed_at, lifted_at)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (hold_reference) DO UPDATE SET
			registration_reference = COALESCE(NULLIF(EXCLUDED.registration_reference, ''),
				relief_hold_view.registration_reference),
			taxpayer_reference = COALESCE(NULLIF(EXCLUDED.taxpayer_reference, ''),
				relief_hold_view.taxpayer_reference),
			tax_type = COALESCE(NULLIF(EXCLUDED.tax_type, ''), relief_hold_view.tax_type),
			placed_at = COALESCE(relief_hold_view.placed_at, EXCLUDED.placed_at),
			lifted_at = COALESCE(relief_hold_view.lifted_at, EXCLUDED.lifted_at)`,
		write.holdReference, write.registrationReference, write.taxpayerReference,
		write.taxType, write.placedAt, write.liftedAt)
	if err != nil {
		return fmt.Errorf("apply relief hold %s: %w", write.holdReference, err)
	}
	return nil
}

type checkpointExecer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func writeSourceCheckpoint(ctx context.Context, db checkpointExecer, source string, at time.Time) error {
	if strings.TrimSpace(source) == "" {
		return errors.New("source checkpoint requires a source")
	}
	if at.IsZero() {
		return errors.New("source checkpoint requires a time")
	}
	_, err := db.Exec(ctx, `INSERT INTO source_checkpoint (source, last_event_time)
		VALUES ($1, $2)
		ON CONFLICT (source) DO UPDATE SET
			last_event_time = GREATEST(source_checkpoint.last_event_time, EXCLUDED.last_event_time)`,
		source, at.UTC().Truncate(time.Microsecond))
	if err != nil {
		return fmt.Errorf("record source checkpoint %s: %w", source, err)
	}
	return nil
}

// ReliefHoldStore is the Filing store capability the relief view needs.
type ReliefHoldStore interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// ReliefHolds reads Filing's local relief hold view and judges its freshness.
// It only reads Filing's own tables and never calls the relief owner.
type ReliefHolds struct {
	db   ReliefHoldStore
	pack *countrypack.Pack
}

// NewReliefHolds builds the relief view reader backed by db and the pack.
func NewReliefHolds(db ReliefHoldStore, pack *countrypack.Pack) *ReliefHolds {
	return &ReliefHolds{db: db, pack: pack}
}

// Hold returns one hold from Filing's view.
func (r *ReliefHolds) Hold(ctx context.Context, holdReference string) (ReliefHoldView, bool, error) {
	if r == nil || r.db == nil {
		return ReliefHoldView{}, false, errors.New("relief hold store unavailable")
	}
	if strings.TrimSpace(holdReference) == "" {
		return ReliefHoldView{}, false, errors.New("relief hold reference is required")
	}
	view, err := scanReliefHold(r.db.QueryRow(ctx,
		`SELECT hold_reference, registration_reference, taxpayer_reference, tax_type,
		        placed_at, lifted_at
		 FROM relief_hold_view WHERE hold_reference = $1`, holdReference))
	if errors.Is(err, pgx.ErrNoRows) {
		return ReliefHoldView{}, false, nil
	}
	if err != nil {
		return ReliefHoldView{}, false, fmt.Errorf("load relief hold %s: %w", holdReference, err)
	}
	return view, true, nil
}

// Holds returns every hold in Filing's view ordered by hold reference.
func (r *ReliefHolds) Holds(ctx context.Context) ([]ReliefHoldView, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("relief hold store unavailable")
	}
	rows, err := r.db.Query(ctx,
		`SELECT hold_reference, registration_reference, taxpayer_reference, tax_type,
		        placed_at, lifted_at
		 FROM relief_hold_view ORDER BY hold_reference`)
	if err != nil {
		return nil, fmt.Errorf("list relief holds: %w", err)
	}
	defer rows.Close()
	var holds []ReliefHoldView
	for rows.Next() {
		view, err := scanReliefHold(rows)
		if err != nil {
			return nil, fmt.Errorf("scan relief hold: %w", err)
		}
		holds = append(holds, view)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate relief holds: %w", err)
	}
	return holds, nil
}

type reliefHoldScanner interface {
	Scan(dest ...any) error
}

func scanReliefHold(row reliefHoldScanner) (ReliefHoldView, error) {
	var view ReliefHoldView
	var placed, lifted *time.Time
	err := row.Scan(&view.HoldReference, &view.RegistrationReference, &view.TaxpayerReference,
		&view.TaxType, &placed, &lifted)
	if err != nil {
		return ReliefHoldView{}, err
	}
	view.PlacedAt = utcTimeOrZero(placed)
	view.LiftedAt = utcTimeOrZero(lifted)
	return view, nil
}

func utcTimeOrZero(value *time.Time) time.Time {
	if value == nil {
		return time.Time{}
	}
	return value.UTC()
}

// Checkpoint returns the last event or heartbeat time recorded for source.
func (r *ReliefHolds) Checkpoint(ctx context.Context, source string) (time.Time, bool, error) {
	if r == nil || r.db == nil {
		return time.Time{}, false, errors.New("relief hold store unavailable")
	}
	var at time.Time
	err := r.db.QueryRow(ctx,
		`SELECT last_event_time FROM source_checkpoint WHERE source = $1`, source).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("load source checkpoint %s: %w", source, err)
	}
	return at.UTC(), true, nil
}

// Fresh reports whether source's checkpoint is within the pack's freshness
// tolerance of cutoff. A missing checkpoint or one older than the tolerance is
// not fresh.
func (r *ReliefHolds) Fresh(ctx context.Context, source string, cutoff time.Time) (bool, error) {
	if r == nil || r.db == nil {
		return false, errors.New("relief hold store unavailable")
	}
	if cutoff.IsZero() {
		return false, errors.New("relief freshness requires a cutoff")
	}
	tolerance := r.pack.ReliefHoldFreshnessTolerance()
	if tolerance <= 0 {
		return false, nil
	}
	checkpoint, found, err := r.Checkpoint(ctx, source)
	if err != nil || !found {
		return false, err
	}
	return !cutoff.UTC().After(checkpoint.Add(tolerance)), nil
}

// Heartbeat records that source was observed at at, advancing its checkpoint
// without moving it backwards.
func (r *ReliefHolds) Heartbeat(ctx context.Context, source string, at time.Time) error {
	if r == nil || r.db == nil {
		return errors.New("relief hold store unavailable")
	}
	return writeSourceCheckpoint(ctx, r.db, source, at)
}
