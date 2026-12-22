package countrypack

import "testing"

func TestE0gFrequencyChainMustFitRegistryVotes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		chain []any
	}{
		{"missing", nil},
		{"truncated", []any{map[string]any{"role": "supervisor", "minimum": 1}}},
		{"wrong role", []any{map[string]any{"role": "checker", "minimum": 1}, map[string]any{"role": "commissioner", "minimum": 1}}},
		{"wrong final", []any{map[string]any{"role": "supervisor", "minimum": 1}, map[string]any{"role": "checker", "minimum": 1}}},
		{"extra vote", []any{map[string]any{"role": "supervisor", "minimum": 1}, map[string]any{"role": "commissioner", "minimum": 2}}},
	} {
		_, err := loadMutated(t, func(m map[string]any) {
			obj(obj(obj(m, "taxes"), "vat"), "frequencyGuard")["chain"] = tc.chain
		})
		if err == nil {
			t.Errorf("accepted %s", tc.name)
		}
	}
}
