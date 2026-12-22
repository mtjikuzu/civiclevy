package countrypack

import "testing"

func TestE12fInvalidAgeRulesRefusePack(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, setting string
		value         any
	}{
		{"missing minimum", "minimumAge", nil},
		{"negative minimum", "minimumAge", -1},
		{"missing maximum", "maximumPlausibleAge", nil},
		{"maximum below minimum", "maximumPlausibleAge", 15},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, func(m map[string]any) { set(m, tc.setting, tc.value) })
			assertNamedFailure(t, err, tc.setting, "")
		})
	}
}

func TestE12fOrganisationCannotAllowMinors(t *testing.T) {
	t.Parallel()
	_, err := loadMutated(t, func(m map[string]any) {
		sub := e12aValidTrustSubtype()
		sub["allowsMinors"] = true
		set(m, "subtypes", []any{sub})
	})
	assertNamedFailure(t, err, "allowsMinors", "")
}
