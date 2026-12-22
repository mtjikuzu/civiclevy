package countrypack

import "testing"

func TestEvidencePackRejectsInvalidLimitsAndTypes(t *testing.T) {
	t.Parallel()
	for field, value := range map[string]any{"linkMinutes": 0, "types": []string{"text/plain"}, "maxMB": 0, "maxAgeDays": -1, "expiryDays": 0} {
		_, err := loadMutated(t, func(m map[string]any) { m["evidence"].(map[string]any)[field] = value })
		if err == nil {
			t.Errorf("accepted invalid %s", field)
		}
	}
}
