package wiring

import (
	"context"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func openFilingOpenedStore(t *testing.T) *store.Store {
	t.Helper()
	_, _, filingStore := openModuleStores(t)
	return filingStore
}

func insertOpenedPeriod(t *testing.T, st *store.Store, periodStart, periodEnd,
	opensOn, state string,
) {
	t.Helper()
	const registration = "typereg-opened"
	_, err := st.Exec(t.Context(),
		`INSERT INTO obligation
		 (reference, registration_reference, return_type, period_start, period_end,
		  opens_on, statutory_due_date, effective_due_date, state)
		 VALUES ($1, $2, 'vat_monthly', $3, $4, $5, $5, $5, $6)`,
		filing.ObligationReference(registration, "vat_monthly", periodStart),
		registration, periodStart, periodEnd, opensOn, state)
	if err != nil {
		t.Fatalf("insert opened obligation %s: %v", periodStart, err)
	}
}

func TestFilingOpenedPeriodsPortReadsRealObligations(t *testing.T) {
	t.Parallel()
	st := openFilingOpenedStore(t)
	pack, err := testpack.Default(clock.NewFixedClock(time.Date(2026, 9, 15, 12, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	const registration = "typereg-opened"
	insertOpenedPeriod(t, st, "2026-06-01", "2026-07-01", "2026-07-01", filing.ObligationCancelled)
	insertOpenedPeriod(t, st, "2026-07-01", "2026-08-01", "2026-08-01", "filed")
	insertOpenedPeriod(t, st, "2026-08-01", "2026-09-01", "2026-09-01", filing.ObligationScheduled)
	insertOpenedPeriod(t, st, "2026-09-01", "2026-10-01", "2026-10-01", filing.ObligationScheduled)

	c := mutableWiringClock{now: time.Date(2026, 9, 15, 12, 0, 0, 0, time.UTC)}
	port := newFilingOpenedPeriods(st, pack)
	got, err := port.OpenedThrough(t.Context(), c.Now(), registration)
	if err != nil {
		t.Fatalf("OpenedThrough: %v", err)
	}
	if want := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Fatalf("OpenedThrough = %s, want %s", got, want)
	}
	c.now = time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	got, err = port.OpenedThrough(t.Context(), c.Now(), registration)
	if err != nil {
		t.Fatalf("OpenedThrough next month: %v", err)
	}
	if want := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Fatalf("OpenedThrough next month = %s, want %s", got, want)
	}
	empty, err := port.OpenedThrough(t.Context(), c.Now(), "typereg-empty")
	if err != nil || !empty.IsZero() {
		t.Fatalf("OpenedThrough empty = %s, %v; want zero", empty, err)
	}
}

func TestFilingOpenedPeriodsPortRefusesInvalidUse(t *testing.T) {
	t.Parallel()
	c := clock.NewFixedClock(time.Date(2026, 9, 15, 12, 0, 0, 0, time.UTC))
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	if _, err := (*filingOpenedPeriods)(nil).OpenedThrough(t.Context(), c.Now(), "reg"); err == nil {
		t.Fatal("nil port returned nil error")
	}
	if _, err := newFilingOpenedPeriods(nil, pack).OpenedThrough(t.Context(), c.Now(), "reg"); err == nil {
		t.Fatal("nil store returned nil error")
	}
	st := openFilingOpenedStore(t)
	if _, err := newFilingOpenedPeriods(st, pack).OpenedThrough(t.Context(), c.Now(), ""); err == nil {
		t.Fatal("empty registration returned nil error")
	}
	if _, err := newFilingOpenedPeriods(st, nil).OpenedThrough(t.Context(), c.Now(), "reg"); err == nil {
		t.Fatal("nil pack returned nil error")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := newFilingOpenedPeriods(st, pack).OpenedThrough(ctx, c.Now(), "reg"); err == nil {
		t.Fatal("canceled context returned nil error")
	}
	badPack := *pack
	badPack.Timezone = "Not/AZone"
	if _, err := newFilingOpenedPeriods(st, &badPack).OpenedThrough(t.Context(), c.Now(), "reg"); err == nil {
		t.Fatal("invalid timezone returned nil error")
	}
}

type mutableWiringClock struct {
	now time.Time
}

func (c *mutableWiringClock) Now() time.Time { return c.now }
