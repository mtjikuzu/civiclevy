package countrypack

import (
	"fmt"
	"strconv"
)

// TIN check algorithms supported by the pack.
const (
	AlgorithmMod11 = "mod11"
	AlgorithmLuhn  = "luhn"
	AlgorithmMod97 = "mod97-10"
)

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
	body := fmt.Sprintf("%0*d", cfg.SerialDigits, serial)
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
		check := 98 - int(serial*100%97)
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
// single substitution, as the startup gate requires.
func checkChecksum(cfg TIN) error {
	serial, found := firstUsableSerial(cfg)
	if !found {
		return fmt.Errorf("pack tin: algorithm admits no serials")
	}

	issued, _, err := issueSerial(serial, cfg)
	if err != nil {
		return err
	}
	if !ValidTIN(issued, cfg) {
		return fmt.Errorf("pack tin: issued value fails validation")
	}

	// Replace one body digit at a time; every result must fail validation.
	body := []byte(issued)
	for i := 0; i < cfg.SerialDigits; i++ {
		original := body[i]
		replacement := byte('0')
		if original == '0' {
			replacement = '1'
		}
		body[i] = replacement
		if ValidTIN(string(body), cfg) {
			return fmt.Errorf("pack tin: checksum misses a single substitution")
		}
		body[i] = original
	}
	return nil
}

func firstUsableSerial(cfg TIN) (int64, bool) {
	for serial := cfg.MinSerial; serial <= cfg.MaxSerial && serial <= cfg.MinSerial+100; serial++ {
		issued, skipped, err := issueSerial(serial, cfg)
		if err != nil {
			return 0, false
		}
		if skipped {
			continue
		}
		if ValidTIN(issued, cfg) {
			return serial, true
		}
	}
	return 0, false
}
