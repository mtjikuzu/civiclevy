package wiring

import (
	"context"
	"errors"
	"fmt"
	"time"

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
}

func newFilingOpenedPeriods(st *store.Store, pack *countrypack.Pack) *filingOpenedPeriods {
	return &filingOpenedPeriods{store: st, pack: pack}
}

// OpenedThrough returns the first day of the latest obligation whose filing
// window has opened, ignoring periods cancelled by a registry fact.
func (f *filingOpenedPeriods) OpenedThrough(ctx context.Context, cutoff time.Time,
	registration string,
) (time.Time, error) {
	if f == nil || f.store == nil {
		return time.Time{}, errors.New("filing opened periods store unavailable")
	}
	if registration == "" || cutoff.IsZero() {
		return time.Time{}, errors.New("filing opened periods registration or cutoff unavailable")
	}
	if f.pack == nil {
		return time.Time{}, errors.New("filing opened periods pack unavailable")
	}
	day, err := f.pack.LocalDay(cutoff)
	if err != nil {
		return time.Time{}, fmt.Errorf("read opened filing periods local day: %w", err)
	}
	return (filing.RegistryReads{Store: f.store}).OpenedThrough(ctx, registration, day)
}
