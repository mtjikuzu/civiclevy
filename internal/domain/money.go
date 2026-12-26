package domain

import (
	"cmp"
	"errors"
	"math/big"
	"strconv"
	"strings"
)

const (
	// HalfUp rounds to nearest, with ties away from zero.
	HalfUp = "half_up"
	// HalfEven rounds to nearest, with ties to the even minor unit.
	HalfEven = "half_even"
)

// SupportsMoneyRounding reports whether Money.Multiply accepts the rounding rule.
func SupportsMoneyRounding(rounding string) bool {
	return rounding == HalfUp || rounding == HalfEven
}

// Money holds signed minor units. Its zero value has no currency and cannot
// participate in a calculation.
type Money struct {
	currency string
	scale    int
	minor    int64
}

// NewMoney attaches the unit of account to a signed minor-unit result.
func NewMoney(currency string, scale int, minor int64) (Money, error) {
	if strings.TrimSpace(currency) == "" || scale < 0 || scale > maxDecimalFractionDigits {
		return Money{}, errors.New("invalid money unit")
	}
	return Money{currency: currency, scale: scale, minor: minor}, nil
}

// ParseMoneyInput returns both the original unsigned decimal for storage
// and its checked minor units for calculation.
func ParseMoneyInput(input string, scale int) (Decimal, int64, error) {
	d, err := ParseDecimal(input, scale)
	if err != nil {
		return Decimal{}, 0, err
	}
	whole, fraction, _ := strings.Cut(input, ".")
	digits := whole + fraction + strings.Repeat("0", scale-len(fraction))
	minor, err := strconv.ParseInt(digits, 10, 64)
	if err != nil {
		return Decimal{}, 0, errors.New("money out of range")
	}
	return d, minor, nil
}

// MinorUnits returns the signed integer at the money's scale.
func (m Money) MinorUnits() int64 { return m.minor }

// String renders the amount as a plain decimal string at its scale.
func (m Money) String() string {
	value := new(big.Int).SetInt64(m.minor)
	sign := ""
	if value.Sign() < 0 {
		sign = "-"
		value.Neg(value)
	}
	digits := value.String()
	if m.scale == 0 {
		return sign + digits
	}
	for len(digits) <= m.scale {
		digits = "0" + digits
	}
	cut := len(digits) - m.scale
	return sign + digits[:cut] + "." + digits[cut:]
}

func (m Money) checkUnit(other Money) error {
	if m.currency == "" || m.currency != other.currency || m.scale != other.scale {
		return errors.New("incompatible money units")
	}
	return nil
}

// Compare orders amounts with identical currency and scale.
func (m Money) Compare(other Money) (int, error) {
	if err := m.checkUnit(other); err != nil {
		return 0, err
	}
	return cmp.Compare(m.minor, other.minor), nil
}

func (m Money) result(value *big.Int) (Money, error) {
	if !value.IsInt64() {
		return Money{}, errors.New("money out of range")
	}
	return NewMoney(m.currency, m.scale, value.Int64())
}

// Add returns the checked sum.
func (m Money) Add(other Money) (Money, error) {
	if err := m.checkUnit(other); err != nil {
		return Money{}, err
	}
	return m.result(new(big.Int).Add(big.NewInt(m.minor), big.NewInt(other.minor)))
}

// Sub returns the checked difference.
func (m Money) Sub(other Money) (Money, error) {
	if err := m.checkUnit(other); err != nil {
		return Money{}, err
	}
	return m.result(new(big.Int).Sub(big.NewInt(m.minor), big.NewInt(other.minor)))
}

// Multiply applies an exact decimal rate and rounds once to minor units.
func (m Money) Multiply(rate Decimal, rounding string) (Money, error) {
	factor, ok := new(big.Rat).SetString(rate.String())
	if !ok {
		return Money{}, errors.New("invalid money multiplier")
	}
	product := factor.Mul(factor, new(big.Rat).SetInt64(m.minor))
	return m.RoundMinorUnits(product, rounding)
}

// RoundMinorUnits rounds an exact total expressed in m's minor units and
// returns it in the same currency and scale.
func (m Money) RoundMinorUnits(total *big.Rat, rounding string) (Money, error) {
	if !SupportsMoneyRounding(rounding) {
		return Money{}, errors.New("unsupported money rounding")
	}
	if total == nil {
		return Money{}, errors.New("missing minor units")
	}
	// QuoRem truncates toward zero. Compare twice the absolute remainder
	// with the denominator before taking one more step in the total's direction.
	remainder := new(big.Int)
	whole, _ := new(big.Int).QuoRem(total.Num(), total.Denom(), remainder)
	remainder.Abs(remainder).Lsh(remainder, 1)
	// Half-even breaks a tie away from zero only when the truncated result is odd.
	tieAway := rounding == HalfUp || whole.Bit(0) == 1
	if cmpHalf := remainder.Cmp(total.Denom()); cmpHalf > 0 || (cmpHalf == 0 && tieAway) {
		whole.Add(whole, big.NewInt(int64(total.Sign())))
	}
	return m.result(whole)
}
