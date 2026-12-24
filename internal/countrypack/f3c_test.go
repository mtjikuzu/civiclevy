package countrypack

import "testing"

func TestF3cReferencePackDeclaresMatchingFinalReturnInterval(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	if got := pack.Filing.FinalReturn.DueIntervalDays; got != 10 {
		t.Fatalf("filing final return interval = %d, want 10", got)
	}
	if pack.Filing.FinalReturn.DueIntervalDays != pack.DeregistrationDueInterval() {
		t.Fatalf("filing final return interval %d differs from registry %d",
			pack.Filing.FinalReturn.DueIntervalDays, pack.DeregistrationDueInterval())
	}
}

func TestF3cFinalReturnIntervalMustMatchRegistry(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(map[string]any)
		fail   bool
	}{
		{name: "missing filing interval", fail: true, mutate: func(m map[string]any) {
			delete(obj(m, "filing"), "finalReturn")
		}},
		{name: "zero filing interval", fail: true, mutate: func(m map[string]any) {
			set(obj(obj(m, "filing"), "finalReturn"), "dueIntervalDays", 0)
		}},
		{name: "out of range", fail: true, mutate: func(m map[string]any) {
			set(obj(obj(m, "filing"), "finalReturn"), "dueIntervalDays", 366)
		}},
		{name: "disagrees with registry default", fail: true, mutate: func(m map[string]any) {
			set(obj(obj(m, "filing"), "finalReturn"), "dueIntervalDays", 14)
		}},
		{name: "agrees with configured registry interval", mutate: func(m map[string]any) {
			set(obj(m, "taxes"), "vat", map[string]any{
				"edition": "Simple VAT 1", "rate": 10,
				"voluntaryFrom": "100000.00", "directFrom": "500000.00",
				"dueDay": 20, "frequency": "monthly", "finalReturnDueDays": 14,
			})
			set(obj(obj(m, "filing"), "finalReturn"), "dueIntervalDays", 14)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, tc.mutate)
			if tc.fail {
				assertNamedFailure(t, err, "filing.finalReturn.dueIntervalDays", "")
				return
			}
			if err != nil {
				t.Fatalf("load matching final return interval: %v", err)
			}
		})
	}
}
