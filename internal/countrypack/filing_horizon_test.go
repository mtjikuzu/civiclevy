package countrypack

import "testing"

func TestF1dReferencePackDeclaresObligationHorizon(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	if pack.Filing.ObligationHorizonMonths != 12 {
		t.Fatalf("obligation horizon = %d, want 12", pack.Filing.ObligationHorizonMonths)
	}
}

func TestF1dObligationHorizonMustBePositive(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		mutate func(map[string]any)
	}{
		{name: "missing", mutate: func(m map[string]any) {
			delete(obj(m, "filing"), "obligationHorizonMonths")
		}},
		{name: "zero", mutate: func(m map[string]any) {
			set(obj(m, "filing"), "obligationHorizonMonths", 0)
		}},
		{name: "negative", mutate: func(m map[string]any) {
			set(obj(m, "filing"), "obligationHorizonMonths", -1)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, tc.mutate)
			assertNamedFailure(t, err, "filing.obligationHorizonMonths", "")
		})
	}
}
