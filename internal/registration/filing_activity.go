package registration

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// FilingActivityDestination is the registry delivery destination that consumes
// accepted Filing return events for the dormancy rule.
const FilingActivityDestination = "registry_filing_activity"

// FilingActivityEvent is the projection input for one accepted Filing return
// version, translated from the Filing return_submitted contract by wiring.
type FilingActivityEvent struct {
	EventID               string
	TaxpayerReference     string
	RegistrationReference string
	ReturnReference       string
	Version               int
	Nil                   bool
	FiledOn               string
	FiledAt               time.Time
}

// FilingActivityConsumer applies accepted Filing return versions to the
// registry's own activity projection at most once per event id.
type FilingActivityConsumer struct {
	store *store.Store
	clock clock.Clock
	pack  *countrypack.Pack
}

// NewFilingActivityConsumer builds the registry consumer for return_submitted.
func NewFilingActivityConsumer(st *store.Store, c clock.Clock,
	pack *countrypack.Pack,
) *FilingActivityConsumer {
	if c == nil {
		c = clock.RealClock{}
	}
	return &FilingActivityConsumer{store: st, clock: c, pack: pack}
}

func validateFilingActivity(destination string, in FilingActivityEvent) error {
	if destination != "" && destination != FilingActivityDestination {
		return fmt.Errorf("filing activity consumer received delivery for destination %q", destination)
	}
	if in.EventID == "" || in.TaxpayerReference == "" || in.RegistrationReference == "" ||
		in.ReturnReference == "" || in.Version < 1 || in.FiledAt.IsZero() {
		return fmt.Errorf("%w: incomplete return_submitted event", domain.ErrMalformedPayload)
	}
	if !validDay(in.FiledOn) {
		return fmt.Errorf("%w: invalid filed_on %q", domain.ErrMalformedPayload, in.FiledOn)
	}
	return nil
}

func (c *FilingActivityConsumer) nilReturnCounts() bool {
	return c.pack == nil || c.pack.KeepsDormantDuties()
}

// Receive records one return_submitted event once and appends qualifying
// taxpayer activity in the same transaction. A nil return counts only when the
// pack keeps filing duties while a taxpayer is dormant.
func (c *FilingActivityConsumer) Receive(ctx context.Context, destination string,
	in FilingActivityEvent,
) error {
	if err := validateFilingActivity(destination, in); err != nil {
		return err
	}
	if c == nil || c.store == nil {
		return fmt.Errorf("filing activity consumer store unavailable")
	}
	now := c.clock.Now().UTC()
	counts := !in.Nil || c.nilReturnCounts()
	err := c.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return c.apply(ctx, tx, in, now, counts)
	})
	if err != nil {
		return fmt.Errorf("receive return_submitted event %s: %w", in.EventID, err)
	}
	return nil
}

func (c *FilingActivityConsumer) apply(ctx context.Context, tx pgx.Tx,
	in FilingActivityEvent, now time.Time, counts bool,
) error {
	found, err := lockTaxpayer(ctx, tx, in.TaxpayerReference)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("record filing return activity: taxpayer %s not found", in.TaxpayerReference)
	}
	day, err := parseDay(in.FiledOn)
	if err != nil {
		return fmt.Errorf("record filing return activity: %w", err)
	}
	tag, err := tx.Exec(ctx,
		`INSERT INTO filing_return_activity
		 (event_id, taxpayer_reference, registration_reference, return_reference,
		  return_version, nil_return, filed_on, filed_at, counts_as_activity, recorded_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		 ON CONFLICT (event_id) DO NOTHING`,
		in.EventID, in.TaxpayerReference, in.RegistrationReference, in.ReturnReference,
		in.Version, in.Nil, day, in.FiledAt.UTC(), counts, now,
	)
	if err != nil {
		return fmt.Errorf("record filing return activity: %w", err)
	}
	if tag.RowsAffected() == 0 || !counts {
		return nil
	}
	return insertTaxpayerActivity(ctx, tx, taxpayerActivityInput{
		taxpayerRef: in.TaxpayerReference, kind: ActivityVATFiling, day: in.FiledOn,
		source: in.ReturnReference, now: now, requestID: in.EventID,
	})
}
