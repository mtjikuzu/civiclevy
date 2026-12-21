package countrypack

import (
	"errors"
	"fmt"
	"strconv"
)

// TIN check algorithms supported by the pack.
const (
	AlgorithmMod11 = "mod11"
	AlgorithmLuhn  = "luhn"
	AlgorithmMod97 = "mod97-10"
)

const settingTinAlgorithm = "tin.algorithm"

// ErrSerialOutOfRange reports a serial outside the configured inclusive range.
var ErrSerialOutOfRange = errors.New("pack tin: serial outside configured range")

// TINRule is the configured permanent identifier rule from a validated pack.
// It issues serials and validates whole strings using only the pack settings.
type TINRule struct {
	cfg TIN
}

// NewTINRule builds a TIN rule and verifies its configuration and checksum
// property. It names the offending setting without exposing its value.
func NewTINRule(cfg TIN) (TINRule, error) {
	if err := validateTINConfig(cfg); err != nil {
		return TINRule{}, err
	}
	if err := checkChecksum(cfg); err != nil {
		return TINRule{}, err
	}
	return TINRule{cfg: cfg}, nil
}

// TINRule returns the rule configured by this validated pack.
func (p *Pack) TINRule() TINRule {
	return TINRule{cfg: p.TIN}
}

// Issue formats serial with the configured width and appends the check
// digits. The second result is true when the configured rule forbids serial
// and the caller must skip it.
func (r TINRule) Issue(serial int64) (string, bool, error) {
	return issueSerial(serial, r.cfg)
}

// ValidTIN reports whether s satisfies the configured format and checksum.
func (r TINRule) ValidTIN(s string) bool {
	return ValidTIN(s, r.cfg)
}

// MinSerial returns the first serial in the configured inclusive range.
func (r TINRule) MinSerial() int64 { return r.cfg.MinSerial }

// MaxSerial returns the last serial in the configured inclusive range.
func (r TINRule) MaxSerial() int64 { return r.cfg.MaxSerial }

// SerialDigits returns the configured serial width.
func (r TINRule) SerialDigits() int { return r.cfg.SerialDigits }

// Algorithm returns the configured check algorithm name.
func (r TINRule) Algorithm() string { return r.cfg.Algorithm }

// CheckDigits returns the number of check digits the configured algorithm
// appends, or zero for an unknown algorithm.
func (r TINRule) CheckDigits() int {
	count, _ := checkDigitCount(r.cfg.Algorithm)
	return count
}

// checkDigitCount returns the number of check digits an algorithm appends.
func checkDigitCount(algorithm string) (int, bool) {
	switch algorithm {
	case AlgorithmMod11, AlgorithmLuhn:
		return 1, true
	case AlgorithmMod97:
		return 2, true
	default:
		return 0, false
	}
}

// issueSerial returns the full TIN for serial and whether the algorithm skips
// that serial. It never fails for a valid configuration.
func issueSerial(serial int64, cfg TIN) (string, bool, error) {
	_, ok := checkDigitCount(cfg.Algorithm)
	if !ok {
		return "", false, fmt.Errorf("pack tin.algorithm: unknown algorithm")
	}
	if serial < cfg.MinSerial || serial > cfg.MaxSerial {
		return "", false, ErrSerialOutOfRange
	}
	body := fmt.Sprintf("%0*d", cfg.SerialDigits, serial)
	if len(body) != cfg.SerialDigits {
		return "", false, fmt.Errorf("pack tin.serialDigits: serial exceeds configured width")
	}
	switch cfg.Algorithm {
	case AlgorithmMod11:
		sum := 0
		for i := 0; i < len(body); i++ {
			if i >= len(cfg.Weights) {
				return "", false, fmt.Errorf("pack tin.weights: wrong weight count")
			}
			sum += int(body[i]-'0') * cfg.Weights[i]
		}
		remainder := sum % 11
		if remainder == 10 {
			return "", true, nil
		}
		return body + strconv.Itoa(remainder), false, nil
	case AlgorithmLuhn:
		return body + strconv.Itoa(luhnCheckDigit(body)), false, nil
	case AlgorithmMod97:
		var remainder int64
		for i := 0; i < len(body); i++ {
			remainder = (remainder*10 + int64(body[i]-'0')) % 97
		}
		check := 98 - int(remainder*100%97)
		return body + fmt.Sprintf("%02d", check), false, nil
	default:
		return "", false, fmt.Errorf("pack tin.algorithm: unknown algorithm")
	}
}

// luhnCheckDigit returns the check digit that makes body a valid Luhn string
// when the digit is appended on the right.
func luhnCheckDigit(body string) int {
	sum := 0
	double := true
	for i := len(body) - 1; i >= 0; i-- {
		d := int(body[i] - '0')
		if double {
			d *= 2
			if d > 9 {
				d -= 9
			}
		}
		sum += d
		double = !double
	}
	return (10 - sum%10) % 10
}

// ValidTIN reports whether s satisfies cfg's format and check algorithm. It
// validates syntax only; it never proves issuance.
func ValidTIN(s string, cfg TIN) bool {
	count, ok := checkDigitCount(cfg.Algorithm)
	if !ok {
		return false
	}
	if len(s) != cfg.SerialDigits+count {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}

	switch cfg.Algorithm {
	case AlgorithmMod11:
		if len(cfg.Weights) != cfg.SerialDigits {
			return false
		}
		sum := 0
		for i := 0; i < cfg.SerialDigits; i++ {
			sum += int(s[i]-'0') * cfg.Weights[i]
		}
		return sum%11 == int(s[cfg.SerialDigits]-'0')
	case AlgorithmLuhn:
		return luhnValid(s)
	case AlgorithmMod97:
		var n int64
		for i := 0; i < len(s); i++ {
			n = n*10 + int64(s[i]-'0')
			n %= 97
		}
		return n == 1
	default:
		return false
	}
}

func luhnValid(s string) bool {
	sum := 0
	double := false
	for i := len(s) - 1; i >= 0; i-- {
		d := int(s[i] - '0')
		if double {
			d *= 2
			if d > 9 {
				d -= 9
			}
		}
		sum += d
		double = !double
	}
	return sum%10 == 0
}

// checkChecksum proves the configured algorithm admits serials and detects a
// single substitution, as the startup gate requires. It checks the range edges
// and every digit position, including check digits.
func checkChecksum(cfg TIN) error {
	first, found := firstUsableSerial(cfg)
	if !found {
		return invalid(settingTinAlgorithm, "algorithm admits no serials")
	}

	samples := []int64{first}
	if last, ok := lastUsableSerial(cfg); ok && last != first {
		samples = append(samples, last)
	}
	for _, serial := range samples {
		issued, skipped, err := issueSerial(serial, cfg)
		if err != nil {
			return err
		}
		if skipped {
			continue
		}
		if !ValidTIN(issued, cfg) {
			return invalid(settingTinAlgorithm, "issued value fails validation")
		}
		if err := checkSubstitutions(issued, cfg); err != nil {
			return err
		}
	}
	return nil
}

// checkSubstitutions proves no single digit replacement in issued still
// validates under cfg.
func checkSubstitutions(issued string, cfg TIN) error {
	for position := 0; position < len(issued); position++ {
		for digit := '0'; digit <= '9'; digit++ {
			if issued[position] == byte(digit) {
				continue
			}
			changed := []byte(issued)
			changed[position] = byte(digit)
			if ValidTIN(string(changed), cfg) {
				setting := settingTinAlgorithm
				if cfg.Algorithm == AlgorithmMod11 {
					setting = "tin.weights"
				}
				return invalid(setting, "checksum misses a single substitution")
			}
		}
	}
	return nil
}

func firstUsableSerial(cfg TIN) (int64, bool) {
	serial := cfg.MinSerial
	for attempts := 0; attempts < 100 && serial <= cfg.MaxSerial; attempts++ {
		issued, skipped, err := issueSerial(serial, cfg)
		if err != nil {
			return 0, false
		}
		if !skipped && ValidTIN(issued, cfg) {
			return serial, true
		}
		if serial == cfg.MaxSerial {
			break
		}
		serial++
	}
	return 0, false
}

func lastUsableSerial(cfg TIN) (int64, bool) {
	serial := cfg.MaxSerial
	for attempts := 0; attempts < 100 && serial >= cfg.MinSerial; attempts++ {
		issued, skipped, err := issueSerial(serial, cfg)
		if err != nil {
			return 0, false
		}
		if !skipped && ValidTIN(issued, cfg) {
			return serial, true
		}
		if serial == cfg.MinSerial {
			break
		}
		serial--
	}
	return 0, false
}
