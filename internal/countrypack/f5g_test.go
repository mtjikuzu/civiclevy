package countrypack

import (
	"strings"
	"testing"
)

func TestF5gReferenceVATMonthlyEnablesAutoCorrectTolerance(t *testing.T) {
	t.Parallel()
	pack, err := LoadWithFS(packsFS, "packs/republic-of-example.json", testClock())
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	def, ok := pack.ReturnDefinition("vat_monthly", "2026-12-01")
	if !ok {
		t.Fatal("reference pack has no vat_monthly definition")
	}
	rule := def.Validations[0]
	if rule.Mode != ValidationModeAutoCorrect || rule.Tolerance != 100 ||
		rule.Kind != ValidationKindEqualsComputed || rule.Tier != ValidationTierBlocking {
		t.Fatalf("vat_monthly auto correction rule = %+v", rule)
	}
}

func TestF5gLoaderRejectsInvalidValidationModesNamingTheRule(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(_ *testing.T, def map[string]any)
		want   []string
	}{
		{
			name: "unknown mode",
			mutate: func(_ *testing.T, def map[string]any) {
				set(f1hValidations(def)[0].(map[string]any), "mode", "manual")
			},
			want: []string{"total_mismatch", "unknown mode"},
		},
		{
			name: "mode on another kind",
			mutate: func(_ *testing.T, def map[string]any) {
				set(f1hValidations(def)[1].(map[string]any), "mode", ValidationModeAutoCorrect)
			},
			want: []string{"input_output_ratio_high", "mode applies only to equals_computed"},
		},
		{
			name: "auto_correct outside blocking tier",
			mutate: func(_ *testing.T, def map[string]any) {
				set(f1hValidations(def)[0].(map[string]any), "tier", ValidationTierWarning)
			},
			want: []string{"total_mismatch", "auto_correct requires blocking tier"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := f1fLoad(t, func(_ map[string]any, defs map[string]map[string]any) {
				tc.mutate(t, defs[f1fVATFileOne])
			})
			assertNamedFailure(t, err, f1hDefinitionsSetting, "")
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("error %q does not contain %q", err, want)
				}
			}
		})
	}
}
