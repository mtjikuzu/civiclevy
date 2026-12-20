package countrypack

import "testing"

func TestE11aValidLEIVectors(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		lei  string
		want bool
	}{
		{"5493001KJTIIGC8Y1R35", true},
		{"5493001KJTIIGC8Y1R36", false},
		{"5493001KJTIIGC8Y1R", false},
		{"5493001KJTIIGC8Y1R3a", false},
	} {
		if got := ValidLEI(tc.lei); got != tc.want {
			t.Errorf("ValidLEI(%q) = %v, want %v", tc.lei, got, tc.want)
		}
	}
}
