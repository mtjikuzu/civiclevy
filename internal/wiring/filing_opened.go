package wiring

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// filingOpenedPeriods answers the registry's opened-periods port from real
// Filing obligations. Registry transactions cannot read Filing's schema, so
// the read runs through the Filing store on the same database.
type filingOpenedPeriods struct {
	store *store.Store
	pack  *countrypack.Pack
	clock clock.Clock
}

func newFilingOpenedPeriods(st *store.Store, pack *countrypack.Pack, c clock.Clock) *filingOpenedPeriods {
	if c == nil {
		c = clock.RealClock{}
	}
	return &filingOpenedPeriods{store: st, pack: pack, clock: c}
}

// OpenedThrough returns the first day of the latest obligation whose filing
// window has opened, ignoring periods cancelled by a registry fact.
func (f *filingOpenedPeriods) OpenedThrough(ctx context.Context, _ pgx.Tx,
	registration string,
) (time.Time, error) {
	if f == nil || f.store == nil {
		return time.Time{}, errors.New("filing opened periods store unavailable")
	}
	if registration == "" {
		return time.Time{}, errors.New("filing opened periods registration unavailable")
	}
	if f.pack == nil {
		return time.Time{}, errors.New("filing opened periods pack unavailable")
	}
	day, err := f.pack.LocalDay(f.clock.Now())
	if err != nil {
		return time.Time{}, fmt.Errorf("read opened filing periods local day: %w", err)
	}
	var periodStart string
	err = f.store.QueryRow(ctx,
		`SELECT period_start FROM obligation
		 WHERE registration_reference = $1 AND opens_on <= $2 AND state <> $3
		 ORDER BY period_start DESC LIMIT 1`,
		registration, day, filing.ObligationCancelled).Scan(&periodStart)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("read opened filing periods for %s: %w", registration, err)
	}
	opened, err := time.Parse(time.DateOnly, periodStart)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse opened filing period %q: %w", periodStart, err)
	}
	return opened.UTC(), nil
}
