package countrypack

import "testing"

func TestE13vRejectInvalidMandatoryTaxMatrix(t *testing.T) {
	t.Parallel()
	for _, codes := range [][]string{{"unknown"}, {"paye", "paye"}} {
		_, err := loadMutated(t, func(m map[string]any) {
			arr(m, "subtypes")[0].(map[string]any)["mandatoryTaxTypes"] = codes
		})
		if err == nil {
			t.Fatalf("loaded invalid matrix %v", codes)
		}
	}
}
