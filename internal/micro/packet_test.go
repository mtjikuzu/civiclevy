package micro

import (
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func TestPacketMustMatchCachedForm(t *testing.T) {
	t.Parallel()
	pack, err := countrypack.Default(clock.NewFixedClock(time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		change  func(map[string]any)
		matches bool
	}{
		{"captured answers", func(map[string]any) {}, true},
		{"changed declaration", func(profile map[string]any) { profile["import_intent"] = true }, false},
		{"missing required answer", func(profile map[string]any) { delete(profile, "given_names") }, false},
		{"unexpected answer", func(profile map[string]any) { profile["bank"] = "extra" }, false},
	} {
		p := Packet{Draft: NewDraft()}
		profile := p.Draft["profile"].(map[string]any)
		for _, f := range Fields(pack) {
			f.Target(profile)[f.Key] = f.Label
		}
		profile[EmployeeCount] = 0
		tc.change(profile)
		if p.MatchesForm(pack) != tc.matches {
			t.Fatal(tc.name)
		}
	}
}
