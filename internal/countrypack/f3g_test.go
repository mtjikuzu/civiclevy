package countrypack

import "testing"

func TestF3gReferencePackDeclaresBackPeriodGraceDays(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	for _, code := range []string{"income_annual", "paye_monthly", "vat_monthly"} {
		rt, ok := pack.ReturnType(code)
		if !ok || rt.BackPeriodGraceDays != 30 {
			t.Fatalf("%s return type = %+v, found=%v; want back period grace 30 days", code, rt, ok)
		}
	}
}

func TestF3gPackRejectsInvalidBackPeriodGraceDays(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		grace int
	}{
		{name: "negative", grace: -1},
		{name: "above bound", grace: 367},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, func(m map[string]any) {
				set(filingReturnType(m, "vat_monthly"), "backPeriodGraceDays", tc.grace)
			})
			assertNamedFailure(t, err, "filing.returnTypes.vat_monthly.backPeriodGraceDays", "")
		})
	}
}
