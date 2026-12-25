package countrypack

import (
	"testing"
	"time"
)

func TestF6cReferencePackDeclaresReliefHoldFreshnessTolerance(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	if got := pack.Filing.ReliefHoldFreshnessMinutes; got != 60 {
		t.Fatalf("filing relief hold freshness minutes = %d, want 60", got)
	}
	if got := pack.ReliefHoldFreshnessTolerance(); got != time.Hour {
		t.Fatalf("relief hold freshness tolerance = %s, want 1h", got)
	}
	var missing *Pack
	if got := missing.ReliefHoldFreshnessTolerance(); got != 0 {
		t.Fatalf("nil pack freshness tolerance = %s, want 0", got)
	}
}

func TestF6cInvalidReliefHoldFreshnessRefusesLoad(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(map[string]any)
	}{
		{name: "missing", mutate: func(m map[string]any) {
			delete(obj(m, "filing"), "reliefHoldFreshnessMinutes")
		}},
		{name: "zero", mutate: func(m map[string]any) {
			set(obj(m, "filing"), "reliefHoldFreshnessMinutes", 0)
		}},
		{name: "negative", mutate: func(m map[string]any) {
			set(obj(m, "filing"), "reliefHoldFreshnessMinutes", -1)
		}},
		{name: "overflows duration", mutate: func(m map[string]any) {
			set(obj(m, "filing"), "reliefHoldFreshnessMinutes", 1<<40)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, tc.mutate)
			assertNamedFailure(t, err, "filing.reliefHoldFreshnessMinutes", "")
		})
	}
}
