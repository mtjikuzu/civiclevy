package registration

import (
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func TestF0pLocalDayResolvesInPackZone(t *testing.T) {
	t.Parallel()

	instant := time.Date(2026, time.December, 15, 23, 30, 0, 0, time.UTC)
	if got := localDay(&countrypack.Pack{Timezone: "Etc/GMT-2"}, instant); got != "2026-12-16" {
		t.Fatalf("localDay in Etc/GMT-2 = %q, want 2026-12-16", got)
	}
	if got := localDay(nil, instant); got != "2026-12-15" {
		t.Fatalf("localDay with nil pack = %q, want 2026-12-15", got)
	}
	if got := localDay(&countrypack.Pack{}, instant); got != "2026-12-15" {
		t.Fatalf("localDay with empty pack timezone = %q, want 2026-12-15", got)
	}
	defer func() {
		if recover() == nil {
			t.Fatal("localDay with invalid timezone did not panic")
		}
	}()
	_ = localDay(&countrypack.Pack{Timezone: "Not/AZone"}, instant)
}

func TestF0pDailyRunUsesNextLocalDayForAheadPack(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, time.December, 15, 12, 0, 0, 0, time.UTC)
	c := clock.NewFixedClock(start)
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	pack.Timezone = "Etc/GMT-2"
	s := newTestServerAt(t, pack, c)
	clk := useMutableClock(t, s)
	clk.Set(start)

	app := approveBusiness(t, s, "000000951", "Zoe", "Zone", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	const nextLocalDay = "2026-12-16"
	batch := createLaterTypeBatch(t, s, tokenOwner, tin,
		map[string]any{"type": "paye", "requested_start": nextLocalDay})
	if len(batch.Registrations) != 1 {
		t.Fatalf("created type batch = %+v", batch)
	}
	payeRef := batch.Registrations[0].Reference
	r7cApproveFuturePAYE(t, s, tin, payeRef, nextLocalDay)

	// 23:30 UTC is 01:30 on the next day in the pack's two-hour-ahead zone.
	clk.Set(time.Date(2026, time.December, 15, 23, 30, 0, 0, time.UTC))
	result, err := s.svc.RunScheduledDaily(t.Context(), "f0p-pack-zone-daily")
	if err != nil {
		t.Fatalf("RunScheduledDaily error = %v", err)
	}
	if result.Date != nextLocalDay || result.Day != nextLocalDay {
		t.Fatalf("daily run day = %q/%q, want %s", result.Date, result.Day, nextLocalDay)
	}
	if result.ActivatedCount != 1 || len(result.Activated) != 1 || result.Activated[0].Reference != payeRef {
		t.Fatalf("daily run activated = %+v, want %s", result.Activated, payeRef)
	}
	if got := scalarString(t, s.store,
		`SELECT to_char(last_run_day, 'YYYY-MM-DD') FROM daily_run_state WHERE id = 1`); got != nextLocalDay {
		t.Fatalf("daily run state day = %q, want %s", got, nextLocalDay)
	}
	if got := scalarString(t, s.store,
		`SELECT state FROM type_registration WHERE reference = $1`, payeRef); got != TypeRegistrationStateActive {
		t.Fatalf("PAYE state after daily run = %q, want active", got)
	}
}
