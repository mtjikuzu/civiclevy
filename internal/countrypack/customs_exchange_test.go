package countrypack

import "testing"

func TestCustomsExchangePolicy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		kind  string
		tiers map[string]int
		valid bool
	}{
		{"customs_broker", map[string]int{"bronze": -3, "none": 0}, true},
		{"unknown", map[string]int{"silver": -5}, false},
		{"public_officer", map[string]int{"silver": -5}, false},
		{"customs_broker", nil, false},
		{"customs_broker", map[string]int{" ": 0}, false},
		{"customs_broker", map[string]int{"silver": 1}, false},
	} {
		_, err := loadMutated(t, func(m map[string]any) {
			set(obj(m, "mandates"), "brokerKind", tc.kind)
			set(obj(obj(m, "risk"), "scoring"), "trustedTrader", tc.tiers)
		})
		if (err == nil) != tc.valid {
			t.Errorf("broker %q tiers %v: %v", tc.kind, tc.tiers, err)
		}
	}
}
