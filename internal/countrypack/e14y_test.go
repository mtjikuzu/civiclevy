package countrypack

import "testing"

func TestE14yCustomsDeadline(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		seconds int
		valid   bool
	}{{-1, false}, {0, false}, {1, true}, {60, true}, {9999999999, false}} {
		_, err := loadMutated(t, func(m map[string]any) { m["customsHoldSeconds"] = tc.seconds })
		if (err == nil) != tc.valid {
			t.Errorf("deadline %d: %v", tc.seconds, err)
		}
	}
}
