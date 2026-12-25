package publiclimit

import (
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func TestWindowUsesBothRollingLimits(t *testing.T) {
	t.Parallel()
	var w Window
	fixedInstant := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	limits := countrypack.PublicLookup{PerClientPerMinute: 2, OverallPerMinute: 3}
	for _, tc := range []struct {
		client       string
		second, want int
	}{
		{"a", 0, 0}, {"b", 5, 0}, {"a", 10, 0}, {"a", 15, 45}, {"c", 20, 40},
		{"c", 60, 0}, {"a", 61, 4}, {"a", 65, 0}, {"a", 66, 4}, {"a", 130, 0},
	} {
		got := w.Admit(tc.client, fixedInstant.Add(time.Duration(tc.second)*time.Second), limits)
		if got != time.Duration(tc.want)*time.Second {
			t.Fatalf("at %d seconds retry %v, want %ds", tc.second, got, tc.want)
		}
	}
}
