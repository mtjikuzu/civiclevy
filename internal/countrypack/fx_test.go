package countrypack

import (
	"strings"
	"testing"
)

func TestFXPolicyRequiresPositiveDatedForeignQuotesAndMoneyTolerance(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		currency, day, rate, tolerance string
	}{
		{"example", leapDay, "1", "0"},
		{"other", "2026-02-29", "1", "0"},
		{"other", leapDay, "0", "0"},
		{"other", leapDay, "1", "0.001"},
	} {
		_, err := loadMutated(t, func(m map[string]any) {
			fx := obj(obj(m, "accounting"), "fx")
			fx["tolerance"] = tc.tolerance
			fx["rates"] = map[string]map[string]string{tc.currency: {tc.day: tc.rate}}
		})
		if err == nil || !strings.Contains(err.Error(), "accounting.fx") {
			t.Errorf("invalid FX settings %+v: %v", tc, err)
		}
	}
}
