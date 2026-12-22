package countrypack

import "testing"

func TestE13cRejectInvalidSimilarityRules(t *testing.T) {
	t.Parallel()
	for key, values := range map[string][]any{
		"genderCodes":      {[]string{}, []string{"x", "x"}, []string{" x"}},
		"tradeNumber":      {map[string]int{"minLength": 4, "maxLength": 3}},
		"phoneticWeight":   {-1, 101},
		"similarityWeight": {-1},
		"birthDateWeight":  {78},
		"genderWeight":     {-1},
		"numberWeight":     {80},
	} {
		for _, v := range values {
			_, err := loadMutated(t, func(m map[string]any) { set(obj(m, "similarity"), key, v) })
			if err == nil {
				t.Errorf("accepted %s = %v", key, v)
			}
		}
	}
}
