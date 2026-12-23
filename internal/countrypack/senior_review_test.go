package countrypack

import "testing"

func TestSeniorReviewPackValidation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		field string
		value any
	}{
		{"minimum", 0}, {"maximum", 4}, {"dualSignOff", nil}, {"dualSignOff", map[string]bool{"unknown": true}},
	} {
		_, err := loadMutated(t, func(pack map[string]any) {
			rules, _ := pack["seniorReview"].(map[string]any)
			rules[tc.field] = tc.value
		})
		if err == nil {
			t.Errorf("accepted invalid %s = %v", tc.field, tc.value)
		}
	}
}
