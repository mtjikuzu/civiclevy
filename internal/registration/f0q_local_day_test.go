package registration

import (
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func TestF0qSnapshotDateUsesLocalDayOnNonUTCPack(t *testing.T) {
	t.Parallel()

	start := fixedInstant
	c := clock.NewFixedClock(start)
	pack, err := countrypack.Default(c)
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	pack.Timezone = "Etc/GMT-2"
	s := newTestServerAt(t, pack, c)
	clk := useMutableClock(t, s)
	clk.Set(start)

	app := approveIndividual(t, s)
	verifiedTurnoverProof(t, s, app.Reference)
	vat := f0oActivateTypes(t, s, app.Taxpayer.TIN, "vat")["vat"]

	// 23:30 UTC is 01:30 on the next local day in the pack's two-hour-ahead zone.
	clk.Set(time.Date(2026, time.December, 15, 23, 30, 0, 0, time.UTC))
	snapshot := f0oSnapshot(t, s, f0oServiceActor(t, "A"), vat.Reference, "", "")
	if snapshot.Date != "2026-12-16" {
		t.Fatalf("snapshot date = %q, want 2026-12-16", snapshot.Date)
	}
}
