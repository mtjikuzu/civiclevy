package countrypack

import "testing"

func TestE13jDomesticRequirementsValidatedOnLoad(t *testing.T) {
	t.Parallel()
	for _, requirements := range [][]string{nil, {"unknown"}, {"bank", "bank"}, {"bank", "address", "fiscal_representative"}} {
		_, err := loadMutated(t, func(m map[string]any) { m["digitalVatDomesticRequirements"] = requirements })
		if (err == nil) != (len(requirements) == 3) {
			t.Fatalf("requirements %v: %v", requirements, err)
		}
	}
}
