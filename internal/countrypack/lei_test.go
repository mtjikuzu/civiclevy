package countrypack

import "testing"

func TestE11aValidLEIVectors(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		lei  string
		want bool
	}{
		{"TEST00SYNTHETICAAA22", true},
		{"TEST00SYNTHETICAAA23", false},
		{"TEST00SYNTHETICAAA", false},
		{"TEST00SYNTHETICAAA3a", false},
	} {
		if got := ValidLEI(tc.lei); got != tc.want {
			t.Errorf("ValidLEI(%q) = %v, want %v", tc.lei, got, tc.want)
		}
	}
}

func TestE11eRejectUnsupportedCRSCodeOnLoad(t *testing.T) {
	t.Parallel()
	_, err := loadMutated(t, func(m map[string]any) { set(m, "crsClassifications", []any{"other"}) })
	assertNamedFailure(t, err, "crsClassifications", "")
}

func TestE11eRejectInvalidResidencyCatalogue(t *testing.T) {
	t.Parallel()
	for _, codes := range [][]string{nil, {"AWAY"}, {"ZZ"}, {"na"}, {"NA", "NA"}} {
		_, err := loadMutated(t, func(m map[string]any) { set(m, "residencyCountries", codes) })
		assertNamedFailure(t, err, "residencyCountries", "")
	}
}
