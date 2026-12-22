package countrypack

import "testing"

func TestE10lInvalidProgrammeRefusesPackLoad(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		field string
		value any
	}{
		{"checklist", []string{}}, {"checklist", []string{"same", "same"}}, {"evidence", []string{"SHORT"}}, {"evidence", []string{"BAD SLOT!"}},
		{"conflicts", nil}, {"conflicts", []string{"unknown"}}, {"conflicts", []string{"savings_fund"}}, {"conflicts", []string{}}, {"validityYears", 0}, {"validityYears", 10000},
	} {
		_, err := loadMutated(t, func(m map[string]any) { obj(obj(m, "programmes"), "savings_fund")[tc.field] = tc.value })
		if err == nil {
			t.Errorf("accepted %s=%v", tc.field, tc.value)
		}
	}
}
