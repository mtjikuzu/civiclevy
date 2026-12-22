package countrypack

import "testing"

func TestE6fInvalidCustomsLookback(t *testing.T) {
	t.Parallel()
	for _, months := range []int{-1, 0} {
		_, err := loadMutated(t, func(m map[string]any) { set(obj(m, "taxes"), "customsLookbackMonths", months) })
		assertNamedFailure(t, err, "taxes.customsLookbackMonths", "")
	}
}

func TestE6fInvalidImportType(t *testing.T) {
	t.Parallel()
	for _, code := range []string{"", "unknown", TaxTypeVAT} {
		_, err := loadMutated(t, func(m map[string]any) { set(obj(m, "taxes"), "importType", code) })
		assertNamedFailure(t, err, "taxes.importType", "")
	}
}
