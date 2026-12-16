package countrypack

import (
	"errors"
	"strings"
)

// parseMoneyMinor parses a nonnegative decimal amount with at most fracDigits
// fractional digits and returns its value in minor units. Excess precision is
// rejected.
func parseMoneyMinor(s string, fracDigits int) (int64, error) {
	intPart, fracPart, hasFrac := strings.Cut(strings.TrimSpace(s), ".")
	if err := validateMoneyShape(intPart, fracPart, hasFrac, fracDigits); err != nil {
		return 0, err
	}

	minor, err := parseDecimalDigits(intPart)
	if err != nil {
		return 0, err
	}
	for i := 0; i < fracDigits; i++ {
		minor *= 10
	}
	if hasFrac {
		frac, err := parseFractionMinor(fracPart, fracDigits)
		if err != nil {
			return 0, err
		}
		minor += frac
	}
	return minor, nil
}

func validateMoneyShape(intPart, fracPart string, hasFrac bool, fracDigits int) error {
	if intPart == "" {
		return errors.New("empty amount")
	}
	if fracDigits < 0 || fracDigits > 9 {
		return errors.New("unsupported fractional digits")
	}
	if strings.ContainsAny(intPart, "+-") {
		return errors.New("negative amount")
	}
	if hasFrac && len(fracPart) > fracDigits {
		return errors.New("excess precision")
	}
	return nil
}

func parseDecimalDigits(s string) (int64, error) {
	var value int64
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, errors.New("non-digit integer part")
		}
		value = value*10 + int64(c-'0')
	}
	return value, nil
}

func parseFractionMinor(s string, fracDigits int) (int64, error) {
	scale := 1
	for i := 0; i < fracDigits-len(s); i++ {
		scale *= 10
	}
	var value int64
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, errors.New("non-digit fractional part")
		}
		value += int64(c-'0') * int64(scale)
		scale /= 10
	}
	return value, nil
}
