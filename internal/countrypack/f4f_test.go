package countrypack

import "testing"

func TestF4fReferencePackMandatoryElectronicSegments(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	if !pack.RequiresElectronicFiling(SizeLarge) {
		t.Fatal("reference pack does not require electronic filing for large")
	}
	if pack.RequiresElectronicFiling(SizeSmall) || pack.RequiresElectronicFiling("") {
		t.Fatal("reference pack requires electronic filing for a non-mandatory segment")
	}
	if (*Pack)(nil).RequiresElectronicFiling(SizeLarge) {
		t.Fatal("nil pack requires electronic filing")
	}
}

func TestF4fPackValidatesMandatoryElectronicSegments(t *testing.T) {
	t.Parallel()
	valid, err := loadMutated(t, func(m map[string]any) {
		set(obj(m, "filing"), "paper", map[string]any{
			"mandatoryElectronicSegments": []any{SizeMicro, SizeLarge},
		})
	})
	if err != nil {
		t.Fatalf("load valid mandatory segments: %v", err)
	}
	if !valid.RequiresElectronicFiling(SizeMicro) || !valid.RequiresElectronicFiling(SizeLarge) ||
		valid.RequiresElectronicFiling(SizeSmall) {
		t.Fatal("loaded mandatory electronic segments differ from the pack")
	}
	for _, tc := range []struct {
		name     string
		segments []any
	}{
		{"unknown", []any{SizeLarge, "pigeon"}},
		{"duplicate", []any{SizeLarge, SizeLarge}},
		{"empty", []any{""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, func(m map[string]any) {
				set(obj(m, "filing"), "paper", map[string]any{
					"mandatoryElectronicSegments": tc.segments,
				})
			})
			assertNamedFailure(t, err, "filing.paper.mandatoryElectronicSegments", "")
		})
	}
}
