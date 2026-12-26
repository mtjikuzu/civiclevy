package countrypack

import "testing"

func TestF1xReferencePackDeclaresHandoffStallThreshold(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	if got := pack.Filing.Handoffs.StalledAfterDays; got != 3 {
		t.Fatalf("filing handoffs stalledAfterDays = %d, want 3", got)
	}
}

func TestF1xInvalidHandoffStallThresholdRefusesLoad(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(map[string]any)
	}{
		{name: "missing", mutate: func(m map[string]any) {
			delete(obj(m, "filing"), "handoffs")
		}},
		{name: "zero", mutate: func(m map[string]any) {
			set(obj(obj(m, "filing"), "handoffs"), "stalledAfterDays", 0)
		}},
		{name: "negative", mutate: func(m map[string]any) {
			set(obj(obj(m, "filing"), "handoffs"), "stalledAfterDays", -1)
		}},
		{name: "too large", mutate: func(m map[string]any) {
			set(obj(obj(m, "filing"), "handoffs"), "stalledAfterDays", 367)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, tc.mutate)
			assertNamedFailure(t, err, "filing.handoffs.stalledAfterDays", "")
		})
	}
}
