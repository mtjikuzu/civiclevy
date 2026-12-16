package domain

import (
	"encoding/json"
	"errors"
	"strings"
)

// MaxDecimalWholeDigits is the largest number of whole digits a money value
// may carry.
const MaxDecimalWholeDigits = 14

// maxDecimalFractionDigits bounds a stored decimal before the pack's own
// configured precision is checked.
const maxDecimalFractionDigits = 9

// Decimal is an exact nonnegative decimal value. It stores the canonical digit
// text and never converts through floating point, so precision and leading
// zeros in the whole and fractional parts survive round trips.
type Decimal struct {
	raw string
}

// ParseDecimal parses an exact nonnegative decimal with up to 14 whole digits
// and at most fracDigits fractional digits. Empty, signed, non-digit and
// excess-precision input is rejected.
func ParseDecimal(s string, fracDigits int) (Decimal, error) {
	if fracDigits < 0 || fracDigits > maxDecimalFractionDigits {
		return Decimal{}, errors.New("unsupported fractional digits")
	}
	return parseDecimal(s, fracDigits)
}

func parseDecimal(s string, maxFrac int) (Decimal, error) {
	if s == "" {
		return Decimal{}, errors.New("empty decimal")
	}
	if strings.HasPrefix(s, "-") {
		return Decimal{}, errors.New("negative decimal")
	}
	if strings.HasPrefix(s, "+") {
		return Decimal{}, errors.New("signed decimal")
	}
	if strings.Count(s, ".") > 1 {
		return Decimal{}, errors.New("multiple decimal points")
	}
	intPart, fracPart, hasFrac := strings.Cut(s, ".")
	if intPart == "" || len(intPart) > MaxDecimalWholeDigits {
		return Decimal{}, errors.New("invalid whole part")
	}
	if !allDigits(intPart) {
		return Decimal{}, errors.New("non-digit whole part")
	}
	if hasFrac {
		if fracPart == "" || len(fracPart) > maxFrac {
			return Decimal{}, errors.New("invalid fractional part")
		}
		if !allDigits(fracPart) {
			return Decimal{}, errors.New("non-digit fractional part")
		}
	}
	return Decimal{raw: s}, nil
}

func allDigits(s string) bool {
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// String returns the exact decimal text.
func (d Decimal) String() string {
	return d.raw
}

// IsZero reports whether every digit is zero.
func (d Decimal) IsZero() bool {
	if d.raw == "" {
		return true
	}
	for _, c := range d.raw {
		if c >= '1' && c <= '9' {
			return false
		}
	}
	return true
}

// IsPositive reports whether d is greater than zero.
func (d Decimal) IsPositive() bool {
	return d.raw != "" && !d.IsZero()
}

// CheckPrecision reports whether d still fits maxFrac fractional digits.
func (d Decimal) CheckPrecision(maxFrac int) error {
	_, err := parseDecimal(d.raw, maxFrac)
	return err
}

// MarshalJSON writes the decimal as a JSON string, never a float.
func (d Decimal) MarshalJSON() ([]byte, error) {
	return json.Marshal(d.raw)
}

// UnmarshalJSON reads a decimal string, enforcing the shared storage bounds.
func (d *Decimal) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		return nil
	}
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return err
	}
	parsed, err := parseDecimal(s, maxDecimalFractionDigits)
	if err != nil {
		return err
	}
	d.raw = parsed.raw
	return nil
}
