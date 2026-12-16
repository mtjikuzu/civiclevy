package countrypack

import (
	"testing"
)

func tinConfig(algorithm string, weights []int) TIN {
	return TIN{
		SerialDigits: 8,
		MinSerial:    1,
		MaxSerial:    99999999,
		Algorithm:    algorithm,
		Weights:      weights,
	}
}

// TestMod11Vectors proves the reference check vectors for weighted mod 11.
func TestMod11Vectors(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	cfg := tinConfig(AlgorithmMod11, []int{9, 8, 7, 6, 5, 4, 3, 2})
	tests := []struct {
		serial int64
		want   string
		skip   bool
	}{
		{serial: 1, want: "000000012"},
		{serial: 5, skip: true},
		{serial: 6, want: "000000061"},
		{serial: 12345678, want: "123456782"},
		{serial: 99999999, want: "999999990"},
	}
	for _, tt := range tests {
		got, skipped, err := issueSerial(tt.serial, cfg)
		if err != nil {
			t.Fatalf("issueSerial(%d) error = %v", tt.serial, err)
		}
		if skipped != tt.skip {
			t.Fatalf("issueSerial(%d) skip = %v, want %v", tt.serial, skipped, tt.skip)
		}
		if !tt.skip && got != tt.want {
			t.Fatalf("issueSerial(%d) = %q, want %q", tt.serial, got, tt.want)
		}
		if !tt.skip && !ValidTIN(got, cfg) {
			t.Fatalf("ValidTIN(%q) = false, want true", got)
		}
	}
}

// TestLuhnVectors proves the reference check vectors for Luhn.
func TestLuhnVectors(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	cfg := tinConfig(AlgorithmLuhn, nil)
	tests := []struct {
		serial int64
		want   string
	}{
		{serial: 1, want: "000000018"},
		{serial: 5, want: "000000059"},
		{serial: 6, want: "000000067"},
		{serial: 12345678, want: "123456782"},
		{serial: 99999999, want: "999999998"},
	}
	for _, tt := range tests {
		got, skipped, err := issueSerial(tt.serial, cfg)
		if err != nil {
			t.Fatalf("issueSerial(%d) error = %v", tt.serial, err)
		}
		if skipped {
			t.Fatalf("issueSerial(%d) unexpectedly skipped", tt.serial)
		}
		if got != tt.want {
			t.Fatalf("issueSerial(%d) = %q, want %q", tt.serial, got, tt.want)
		}
		if !ValidTIN(got, cfg) {
			t.Fatalf("ValidTIN(%q) = false, want true", got)
		}
	}
}

// TestMod97Vectors proves the reference check vectors for ISO 7064 Mod 97-10.
func TestMod97Vectors(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	cfg := tinConfig(AlgorithmMod97, nil)
	tests := []struct {
		serial int64
		want   string
	}{
		{serial: 1, want: "0000000195"},
		{serial: 5, want: "0000000583"},
		{serial: 6, want: "0000000680"},
		{serial: 12345678, want: "1234567889"},
		{serial: 99999999, want: "9999999952"},
	}
	for _, tt := range tests {
		got, skipped, err := issueSerial(tt.serial, cfg)
		if err != nil {
			t.Fatalf("issueSerial(%d) error = %v", tt.serial, err)
		}
		if skipped {
			t.Fatalf("issueSerial(%d) unexpectedly skipped", tt.serial)
		}
		if got != tt.want {
			t.Fatalf("issueSerial(%d) = %q, want %q", tt.serial, got, tt.want)
		}
		if !ValidTIN(got, cfg) {
			t.Fatalf("ValidTIN(%q) = false, want true", got)
		}
	}
}

// TestValidTINRejectsSingleDigitChange proves every single-digit substitution
// fails validation for the reference mod 11 configuration.
func TestValidTINRejectsSingleDigitChange(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	cfg := tinConfig(AlgorithmMod11, []int{9, 8, 7, 6, 5, 4, 3, 2})
	valid := "000000012"
	for i := 0; i < len(valid); i++ {
		replacement := byte('0')
		if valid[i] == '0' {
			replacement = '1'
		}
		changed := []byte(valid)
		changed[i] = replacement
		if ValidTIN(string(changed), cfg) {
			t.Fatalf("ValidTIN(%q) = true for a single substitution", changed)
		}
	}
}

// TestValidTINRejectsWrongWidth proves wrong-width inputs fail.
func TestValidTINRejectsWrongWidth(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	cfg := tinConfig(AlgorithmMod11, []int{9, 8, 7, 6, 5, 4, 3, 2})
	for _, s := range []string{"", "00000001", "0000000123", "A00000012"} {
		if ValidTIN(s, cfg) {
			t.Fatalf("ValidTIN(%q) = true, want false", s)
		}
	}
}
