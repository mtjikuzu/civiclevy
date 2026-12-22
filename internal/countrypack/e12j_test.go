package countrypack

import "testing"

func TestE12jApplicationCreateLimitsValidatedAtLoad(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		field string
		value any
	}{
		{"maximum", nil}, {"maximum", 0}, {"windowMinutes", -1}, {"windowMinutes", 1 << 30},
	} {
		_, err := loadMutated(t, func(m map[string]any) { set(obj(m, "applicationCreates"), tc.field, tc.value) })
		assertNamedFailure(t, err, "applicationCreates."+tc.field, "")
	}
}
