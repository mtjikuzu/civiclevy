package countrypack

import (
	"errors"
	"strings"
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

// TestTINRuleAcrossRange proves the configured rule issues and validates the
// range edges and worked serials for every supported algorithm.
func TestTINRuleAcrossRange(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	weights := []int{9, 8, 7, 6, 5, 4, 3, 2}
	tests := []struct {
		name      string
		algorithm string
		weights   []int
		checkLen  int
		minWant   string
		maxWant   string
		skipFive  bool
	}{
		{name: "mod11", algorithm: AlgorithmMod11, weights: weights, checkLen: 1,
			minWant: "000000012", maxWant: "999999990", skipFive: true},
		{name: "luhn", algorithm: AlgorithmLuhn, checkLen: 1,
			minWant: "000000018", maxWant: "999999998", skipFive: false},
		{name: "mod97", algorithm: AlgorithmMod97, checkLen: 2,
			minWant: "0000000195", maxWant: "9999999952", skipFive: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assertRuleRangeCase(t, tt.algorithm, tt.weights, tt.checkLen, tt.minWant, tt.maxWant, tt.skipFive)
		})
	}
}

func assertRuleRangeCase(t *testing.T, algorithm string, weights []int, checkLen int, minWant, maxWant string, skipFive bool) {
	t.Helper()
	rule, err := NewTINRule(tinConfig(algorithm, weights))
	if err != nil {
		t.Fatalf("NewTINRule: %v", err)
	}
	if rule.Algorithm() != algorithm || rule.SerialDigits() != 8 || rule.CheckDigits() != checkLen {
		t.Fatalf("rule settings = %s/%d/%d", rule.Algorithm(), rule.SerialDigits(), rule.CheckDigits())
	}
	if rule.MinSerial() != 1 || rule.MaxSerial() != 99999999 {
		t.Fatalf("rule range = %d..%d", rule.MinSerial(), rule.MaxSerial())
	}
	minTin, skipped, err := rule.Issue(rule.MinSerial())
	if err != nil || skipped || minTin != minWant {
		t.Fatalf("Issue(min) = %q skipped=%v err=%v, want %q", minTin, skipped, err, minWant)
	}
	maxTin, skipped, err := rule.Issue(rule.MaxSerial())
	if err != nil || skipped || maxTin != maxWant {
		t.Fatalf("Issue(max) = %q skipped=%v err=%v, want %q", maxTin, skipped, err, maxWant)
	}
	if !rule.ValidTIN(minTin) || !rule.ValidTIN(maxTin) {
		t.Fatalf("range edge validation failed: %q %q", minTin, maxTin)
	}
	five, skipped, err := rule.Issue(5)
	if err != nil || skipped != skipFive {
		t.Fatalf("Issue(5) = %q skipped=%v err=%v, want skip=%v", five, skipped, err, skipFive)
	}
}

// TestTINRuleRejectsSingleDigitChangeForManySamples proves every single-digit
// substitution and wrong width fails validation across many samples, including
// range edges.
func TestTINRuleRejectsSingleDigitChangeForManySamples(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	weights := []int{9, 8, 7, 6, 5, 4, 3, 2}
	configs := []TIN{
		tinConfig(AlgorithmMod11, weights),
		tinConfig(AlgorithmLuhn, nil),
		tinConfig(AlgorithmMod97, nil),
	}
	serials := []int64{1, 2, 4, 6, 12, 12345678, 50000000, 99999999}
	for _, cfg := range configs {
		assertTINRuleSamples(t, TINRule{cfg: cfg}, serials)
	}
}

func assertTINRuleSamples(t *testing.T, rule TINRule, serials []int64) {
	t.Helper()
	validSamples := 0
	for _, serial := range serials {
		issued, skipped, err := rule.Issue(serial)
		if err != nil {
			t.Fatalf("Issue(%d): %v", serial, err)
		}
		if skipped {
			continue
		}
		validSamples++
		if !rule.ValidTIN(issued) {
			t.Fatalf("ValidTIN(%q) = false", issued)
		}
		assertNoSingleSubstitution(t, rule, issued)
		for _, wrong := range []string{issued[:len(issued)-1], issued + "0", "0" + issued} {
			if rule.ValidTIN(wrong) {
				t.Fatalf("ValidTIN(%q) = true for wrong width", wrong)
			}
		}
		withLetter := []byte(issued)
		withLetter[0] = 'A'
		if rule.ValidTIN(string(withLetter)) {
			t.Fatalf("ValidTIN(%q) = true for non-digit", withLetter)
		}
	}
	if validSamples < 6 {
		t.Fatalf("algorithm %s produced only %d valid samples", rule.Algorithm(), validSamples)
	}
}

func assertNoSingleSubstitution(t *testing.T, rule TINRule, issued string) {
	t.Helper()
	for position := 0; position < len(issued); position++ {
		for digit := '0'; digit <= '9'; digit++ {
			if issued[position] == byte(digit) {
				continue
			}
			changed := []byte(issued)
			changed[position] = byte(digit)
			if rule.ValidTIN(string(changed)) {
				t.Fatalf("ValidTIN(%q) = true after changing position %d of %q", changed, position, issued)
			}
		}
	}
}

func assertOutOfRangeRejected(t *testing.T, rule TINRule) {
	t.Helper()
	for _, serial := range []int64{0, -1, rule.MaxSerial() + 1} {
		if _, _, err := rule.Issue(serial); !errors.Is(err, ErrSerialOutOfRange) {
			t.Fatalf("Issue(%d) = %v, want ErrSerialOutOfRange", serial, err)
		}
	}
}

func assertUnknownAlgorithmRejected(t *testing.T) {
	t.Helper()
	if (TINRule{cfg: TIN{Algorithm: "unknown"}}).CheckDigits() != 0 {
		t.Fatal("CheckDigits for unknown algorithm = nonzero")
	}
	issueSerialUnknown, _, err := issueSerial(1, TIN{MinSerial: 1, MaxSerial: 9, SerialDigits: 1, Algorithm: "unknown"})
	if err == nil || issueSerialUnknown != "" {
		t.Fatalf("issueSerial unknown algorithm = %q %v, want error", issueSerialUnknown, err)
	}
	if _, _, err := issueSerial(100, TIN{MinSerial: 1, MaxSerial: 100, SerialDigits: 1, Algorithm: AlgorithmMod11, Weights: []int{1}}); err == nil {
		t.Fatal("issueSerial beyond configured width = nil error, want error")
	}
	if ValidTIN("000000012", TIN{Algorithm: "unknown"}) {
		t.Fatal("ValidTIN accepted unknown algorithm")
	}
	if _, ok := firstUsableSerial(TIN{SerialDigits: 1, MinSerial: 5, MaxSerial: 5, Algorithm: AlgorithmMod11, Weights: []int{2}}); ok {
		t.Fatal("firstUsableSerial found only forbidden serial 5")
	}
}

// TestTINRuleRejectsBadConfigurationAndOutOfRangeRange proves configuration
// errors name the setting without its value and out-of-range serials fail.
func TestTINRuleRejectsBadConfigurationAndOutOfRangeRange(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	weights := []int{9, 8, 7, 6, 5, 4, 3, 2}
	rule, err := NewTINRule(tinConfig(AlgorithmMod11, weights))
	if err != nil {
		t.Fatalf("NewTINRule: %v", err)
	}
	assertOutOfRangeRejected(t, rule)
	assertUnknownAlgorithmRejected(t)

	badWeights := append([]int(nil), weights...)
	badWeights[0] = 11
	tests := []struct {
		name    string
		cfg     TIN
		setting string
		value   string
	}{
		{name: "unknown algorithm", cfg: tinConfig("unknown", nil), setting: "tin.algorithm"},
		{name: "weights for weightless algorithm", cfg: tinConfig(AlgorithmLuhn, weights), setting: "tin.weights", value: "9"},
		{name: "nonpositive weight", cfg: tinConfig(AlgorithmMod11, []int{0, 8, 7, 6, 5, 4, 3, 2}), setting: "tin.weights", value: "0"},
		{name: "range exceeds width", cfg: TIN{SerialDigits: 2, MinSerial: 1, MaxSerial: 100, Algorithm: AlgorithmLuhn}, setting: "tin", value: "100"},
		{name: "impossible serial range", cfg: TIN{SerialDigits: 2, MinSerial: 2, MaxSerial: 1, Algorithm: AlgorithmLuhn}, setting: "tin", value: "1"},
		{name: "admits no serial", cfg: TIN{SerialDigits: 1, MinSerial: 5, MaxSerial: 5, Algorithm: AlgorithmMod11, Weights: []int{2}}, setting: "tin.algorithm", value: "5"},
		{name: "misses substitution", cfg: tinConfig(AlgorithmMod11, badWeights), setting: "tin.weights", value: "11"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := NewTINRule(tt.cfg)
			if err == nil {
				t.Fatalf("NewTINRule = nil, want error naming %q", tt.setting)
			}
			if !strings.Contains(err.Error(), tt.setting) {
				t.Fatalf("error %q does not name setting %q", err, tt.setting)
			}
			if tt.value != "" && strings.Contains(err.Error(), tt.value) {
				t.Fatalf("error %q exposed value %q", err, tt.value)
			}
		})
	}
}

// TestDefaultPackTINRule proves the reference pack exposes its configured rule.
func TestDefaultPackTINRule(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("Default: %v", err)
	}
	rule := pack.TINRule()
	if rule.Algorithm() != AlgorithmMod11 || rule.SerialDigits() != 8 || rule.CheckDigits() != 1 {
		t.Fatalf("pack rule = %s/%d/%d", rule.Algorithm(), rule.SerialDigits(), rule.CheckDigits())
	}
	got, skipped, err := rule.Issue(1)
	if err != nil || skipped || got != "000000012" || !rule.ValidTIN(got) {
		t.Fatalf("pack rule Issue(1) = %q skipped=%v err=%v", got, skipped, err)
	}
}
