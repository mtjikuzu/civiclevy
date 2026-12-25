package countrypack

import "testing"

func TestF2dReferencePackConfiguresLatenessLookback(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	if pack.Filing.Lateness.LookbackMonths != 12 {
		t.Fatalf("filing.lateness.lookbackMonths = %d, want 12",
			pack.Filing.Lateness.LookbackMonths)
	}
}

func TestF2dInvalidLatenessLookbackRefusesLoad(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		setting string
		mutate  func(map[string]any)
	}{
		{
			name:    "missing lateness",
			setting: "filing.lateness.lookbackMonths",
			mutate: func(m map[string]any) {
				delete(obj(m, "filing"), "lateness")
			},
		},
		{
			name:    "zero lookback",
			setting: "filing.lateness.lookbackMonths",
			mutate: func(m map[string]any) {
				set(obj(obj(m, "filing"), "lateness"), "lookbackMonths", 0)
			},
		},
		{
			name:    "negative lookback",
			setting: "filing.lateness.lookbackMonths",
			mutate: func(m map[string]any) {
				set(obj(obj(m, "filing"), "lateness"), "lookbackMonths", -1)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, tc.mutate)
			assertNamedFailure(t, err, tc.setting, "")
		})
	}
}
