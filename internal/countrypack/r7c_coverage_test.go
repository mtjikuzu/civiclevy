package countrypack

import "testing"

func TestScheduledVATNeverDefaultsToMonthly(t *testing.T) {
	t.Parallel()
	pack, err := loadMutated(t, func(m map[string]any) { delete(obj(obj(m, "taxes"), "vat"), "frequency") })
	if err != nil {
		t.Fatal(err)
	}
	if frequency, ok := pack.ActivationCadence(TaxTypeVAT); ok || frequency != "" {
		t.Fatal(frequency, ok)
	}
	if frequency, ok := pack.ActivationCadence("customs_excise"); !ok || frequency != "" {
		t.Fatal(frequency, ok)
	}
	if frequency, ok := pack.ActivationCadence("paye"); !ok || frequency != FrequencyMonthly {
		t.Fatal(frequency, ok)
	}
}

func TestInvalidFilingCadencesRejectedAtLoad(t *testing.T) {
	t.Parallel()
	for _, f := range []string{"weekly", "non_regular"} {
		if _, err := loadMutated(t, func(m map[string]any) { set(obj(obj(m, "taxes"), "vat"), "frequency", f) }); err == nil {
			t.Fatal(f)
		}
	}
}
