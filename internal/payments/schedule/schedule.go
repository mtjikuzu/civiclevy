// Package schedule calculates instalment plans in exact fractions.
// It has no storage: callers supply the principal, periodic rate, count and
// rounding rule, and receive each instalment's capital and interest.
package schedule

import (
	"errors"
	"math/big"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Instalment is the capital and interest due in one period.
type Instalment struct {
	Capital  domain.Money
	Interest domain.Money
}

// Errors identifying unusable schedule inputs.
var (
	ErrPrincipal = errors.New("schedule principal must not be negative")
	ErrCount     = errors.New("schedule count must be positive")
	ErrRate      = errors.New("schedule rate must be a non-negative decimal")
	ErrRounding  = errors.New("unsupported schedule rounding")
)

type inputs struct {
	minor int64
	rate  *big.Rat
	count int
	zero  domain.Money
}

func prepare(principal domain.Money, rate domain.Decimal, count int, rounding string) (inputs, error) {
	if principal.MinorUnits() < 0 {
		return inputs{}, ErrPrincipal
	}
	zero, err := principal.Sub(principal)
	if err != nil {
		return inputs{}, err
	}
	if count < 1 {
		return inputs{}, ErrCount
	}
	r, ok := new(big.Rat).SetString(rate.String())
	if !ok || r.Sign() < 0 {
		return inputs{}, ErrRate
	}
	if !domain.SupportsMoneyRounding(rounding) {
		return inputs{}, ErrRounding
	}
	return inputs{minor: principal.MinorUnits(), rate: r, count: count, zero: zero}, nil
}

func (in inputs) money(minor int64, rounding string) (domain.Money, error) {
	return in.zero.RoundMinorUnits(new(big.Rat).SetInt64(minor), rounding)
}

// Annuity returns equal totals over the term, with interest charged on the
// remaining balance. The equal payment is rounded once; each period's interest
// is rounded once on the exact balance and its capital is the rest of that
// rounded payment. The final capital is whatever principal the earlier rounded
// capitals leave.
func Annuity(principal domain.Money, rate domain.Decimal, count int, rounding string) ([]Instalment, error) {
	in, err := prepare(principal, rate, count, rounding)
	if err != nil {
		return nil, err
	}
	if in.rate.Sign() == 0 {
		return equalPrincipal(in, rounding)
	}
	paymentExact := annuityPayment(in.minor, in.rate, in.count)
	payment, err := in.zero.RoundMinorUnits(paymentExact, rounding)
	if err != nil {
		return nil, err
	}
	paymentMinor := payment.MinorUnits()

	balance := new(big.Rat).SetInt64(in.minor)
	remaining := in.minor
	instalments := make([]Instalment, 0, in.count)
	for i := range in.count {
		interestExact := new(big.Rat).Mul(balance, in.rate)
		interest, err := in.zero.RoundMinorUnits(interestExact, rounding)
		if err != nil {
			return nil, err
		}
		capitalMinor := remaining
		if i < in.count-1 {
			capitalMinor = min(paymentMinor-interest.MinorUnits(), remaining)
		}
		remaining -= capitalMinor
		capital, err := in.money(capitalMinor, rounding)
		if err != nil {
			return nil, err
		}
		instalments = append(instalments, Instalment{Capital: capital, Interest: interest})
		balance.Sub(balance, paymentExact)
		balance.Add(balance, interestExact)
	}
	return instalments, nil
}

// annuityPayment returns principal * r * (1+r)^n / ((1+r)^n - 1) as an
// exact fraction, without negative powers.
func annuityPayment(minor int64, rate *big.Rat, count int) *big.Rat {
	rNum := new(big.Int).Set(rate.Num())
	rDen := new(big.Int).Set(rate.Denom())
	growth := new(big.Int).Add(rNum, rDen)
	power := big.NewInt(int64(count))
	growthPower := new(big.Int).Exp(growth, power, nil)
	denominatorPower := new(big.Int).Exp(rDen, power, nil)
	denominator := new(big.Int).Sub(growthPower, denominatorPower)
	denominator.Mul(denominator, rDen)
	numerator := new(big.Int).Mul(big.NewInt(minor), rNum)
	numerator.Mul(numerator, growthPower)
	return new(big.Rat).SetFrac(numerator, denominator)
}

// EqualPrincipal returns equal capital instalments with interest on the exact
// remaining balance. The rounded equal capital is repeated while principal
// remains; the final instalment's capital is the unrounded remainder.
func EqualPrincipal(principal domain.Money, rate domain.Decimal, count int, rounding string) ([]Instalment, error) {
	in, err := prepare(principal, rate, count, rounding)
	if err != nil {
		return nil, err
	}
	return equalPrincipal(in, rounding)
}

func equalPrincipal(in inputs, rounding string) ([]Instalment, error) {
	step := new(big.Rat).SetFrac(big.NewInt(in.minor), big.NewInt(int64(in.count)))
	equalCapital, err := in.zero.RoundMinorUnits(step, rounding)
	if err != nil {
		return nil, err
	}
	equalMinor := equalCapital.MinorUnits()

	balance := new(big.Rat).SetInt64(in.minor)
	remaining := in.minor
	instalments := make([]Instalment, 0, in.count)
	for i := range in.count {
		interestExact := new(big.Rat).Mul(balance, in.rate)
		interest, err := in.zero.RoundMinorUnits(interestExact, rounding)
		if err != nil {
			return nil, err
		}
		capitalMinor := remaining
		if i < in.count-1 {
			capitalMinor = min(equalMinor, remaining)
		}
		remaining -= capitalMinor
		capital, err := in.money(capitalMinor, rounding)
		if err != nil {
			return nil, err
		}
		instalments = append(instalments, Instalment{Capital: capital, Interest: interest})
		balance.Sub(balance, step)
	}
	return instalments, nil
}
