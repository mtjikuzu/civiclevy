package countrypack

import "testing"

func TestInvalidRegistrationDeadlinesFailLoad(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		field string
		value any
	}{
		{"review", 0}, {"review", 9999999}, {"holidays", nil}, {"correction", -1}, {"legalOpinion", 0}, {"weekdays", []int{}}, {"weekdays", []int{7}}, {"weekdays", []int{1, 1}}, {"holidays", []string{"2026-02-30"}}, {"holidays", []string{"2026-01-01", "2026-01-01"}},
	} {
		_, err := loadMutated(t, func(m map[string]any) { set(obj(obj(m, "processing"), "deadlines"), tc.field, tc.value) })
		if err == nil {
			t.Errorf("accepted %s = %v", tc.field, tc.value)
		}
	}
}
