package countrypack

import "testing"

func TestCIProbeValue(t *testing.T) {
	t.Parallel()
	if got := CIProbeValue(2); got != 7 {
		t.Fatalf("CIProbeValue(2) = %d, want 7", got)
	}
}
