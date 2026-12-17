package countrypack

import "testing"

func TestR7cActivationScheduleCoverage(t *testing.T) {
	t.Parallel()
	pack := &Pack{}
	if frequency, start := pack.ActivationSchedule("paye", "2026-12-15"); frequency != "" || start != "" {
		t.Fatalf("non-VAT activation schedule = %q, %q; want empty", frequency, start)
	}
	if frequency, start := pack.ActivationSchedule(TaxTypeVAT, "2026-12-15"); frequency != FrequencyMonthly || start != "2026-12-15" {
		t.Fatalf("VAT fallback activation schedule = %q, %q", frequency, start)
	}
}
