package countrypack

import (
	"strings"
	"testing"
)

const (
	impairmentFromDaysKey = "fromDays"
	impairmentRateKey     = "rate"
	impairmentHalfRate    = "0.50"
)

func TestReferencePackImpairmentBands(t *testing.T) {
	t.Parallel()
	p, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	bands := p.Accounting.Impairment.AgeBands
	if len(bands) != 2 || bands[0].FromDays != 0 || !bands[0].Rate.IsZero() ||
		bands[1].FromDays != 366 || bands[1].Rate.String() != impairmentHalfRate {
		t.Fatalf("impairment bands = %+v", bands)
	}
}

func TestAccountingRejectsInvalidImpairmentBands(t *testing.T) {
	t.Parallel()
	band := func(fromDays int, rate string) map[string]any {
		return map[string]any{impairmentFromDaysKey: fromDays, impairmentRateKey: rate}
	}
	for _, tc := range []struct {
		name  string
		bands any
	}{
		{"missing", []any{}},
		{"not starting at zero", []any{band(1, impairmentHalfRate)}},
		{"negative age", []any{band(-1, impairmentHalfRate)}},
		{"unordered", []any{band(0, "0.00"), band(0, impairmentHalfRate)}},
		{"rate above one", []any{band(0, "1.50")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, func(m map[string]any) {
				obj(obj(m, "accounting"), "impairment")["ageBands"] = tc.bands
			})
			if err == nil || !strings.Contains(err.Error(), "accounting.impairment") {
				t.Fatalf("bands %v: got %v, want an accounting.impairment failure", tc.bands, err)
			}
		})
	}
}
