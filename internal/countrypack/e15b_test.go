package countrypack

import "testing"

func TestE15bBindingLimitsValidatedAtLoad(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		field string
		value any
	}{
		{"codeMinutes", 0}, {"codeMinutes", 1 << 30}, {"maximum", nil}, {"maximum", 0}, {"windowMinutes", -1}, {"windowMinutes", 1 << 30},
	} {
		_, err := loadMutated(t, func(m map[string]any) { set(obj(m, "accountBinding"), tc.field, tc.value) })
		assertNamedFailure(t, err, "accountBinding."+tc.field, "")
	}
}
