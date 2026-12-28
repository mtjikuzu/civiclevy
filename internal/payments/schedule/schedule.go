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
	ErrStep      = errors.New("schedule step must be a non-negative decimal")
	ErrWeights   = errors.New("schedule weights must match the count, be non-negative and total positive")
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
	equal := new(big.Rat).SetFrac(big.NewInt(in.minor), big.NewInt(int64(in.count)))
	exact := make([]*big.Rat, in.count)
	for i := range exact {
		exact[i] = new(big.Rat).Set(equal)
	}
	return in.assemble(rounding, exact, roundedPicker(in, rounding))
}

// Seasonal returns capital spread across the instalments by the given weights,
// with interest charged on the exact remaining balance. There must be one
// non-negative weight per instalment and their total must be positive. Each
// instalment except the last rounds its exact share once by the policy; the
// final instalment takes whatever principal remains.
func Seasonal(principal domain.Money, rate domain.Decimal, count int, rounding string, weights []int) ([]Instalment, error) {
	in, err := prepare(principal, rate, count, rounding)
	if err != nil {
		return nil, err
	}
	if len(weights) != in.count {
		return nil, ErrWeights
	}
	exact, ok := seasonalExact(in.minor, weights)
	if !ok {
		return nil, ErrWeights
	}
	return in.assemble(rounding, exact, roundedPicker(in, rounding))
}

func seasonalExact(minor int64, weights []int) ([]*big.Rat, bool) {
	total := new(big.Int)
	for _, weight := range weights {
		if weight < 0 {
			return nil, false
		}
		total.Add(total, big.NewInt(int64(weight)))
	}
	if total.Sign() <= 0 {
		return nil, false
	}
	exact := make([]*big.Rat, len(weights))
	for i, weight := range weights {
		numerator := new(big.Int).Mul(big.NewInt(minor), big.NewInt(int64(weight)))
		exact[i] = new(big.Rat).SetFrac(numerator, new(big.Int).Set(total))
	}
	return exact, true
}

// StepUp returns capital that grows by step from each instalment to the next,
// with interest charged on the exact remaining balance. A step of 0.05 raises
// each instalment's capital by five percent over the one before. The first
// capitals come from the exact geometric series; each except the last rounds
// once by the policy while staying non-decreasing and leaving room for the
// instalments still to come. The final capital absorbs the remainder.
func StepUp(principal domain.Money, rate domain.Decimal, count int, rounding string, step domain.Decimal) ([]Instalment, error) {
	in, err := prepare(principal, rate, count, rounding)
	if err != nil {
		return nil, err
	}
	growth, ok := new(big.Rat).SetString(step.String())
	if !ok || growth.Sign() < 0 {
		return nil, ErrStep
	}
	return in.assemble(rounding, stepUpExact(in.minor, growth, in.count), stepUpPicker(in, rounding))
}

func stepUpExact(minor int64, step *big.Rat, count int) []*big.Rat {
	growth := new(big.Rat).Add(new(big.Rat).SetInt64(1), step)
	powers := make([]*big.Rat, count)
	power := new(big.Rat).SetInt64(1)
	sum := new(big.Rat)
	for i := range powers {
		powers[i] = new(big.Rat).Set(power)
		sum.Add(sum, power)
		power.Mul(power, growth)
	}
	base := new(big.Rat).SetInt64(minor)
	base.Quo(base, sum)
	for i := range powers {
		powers[i].Mul(powers[i], base)
	}
	return powers
}

type capitalPicker func(index int, exact *big.Rat, remaining, previous int64) (int64, error)

func roundedPicker(in inputs, rounding string) capitalPicker {
	return func(_ int, exact *big.Rat, remaining, _ int64) (int64, error) {
		capital, err := in.zero.RoundMinorUnits(exact, rounding)
		if err != nil {
			return 0, err
		}
		return min(capital.MinorUnits(), remaining), nil
	}
}

func stepUpPicker(in inputs, rounding string) capitalPicker {
	return func(index int, exact *big.Rat, remaining, previous int64) (int64, error) {
		capital, err := in.zero.RoundMinorUnits(exact, rounding)
		if err != nil {
			return 0, err
		}
		capMinor := remaining / int64(in.count-index)
		return max(min(capital.MinorUnits(), capMinor), previous), nil
	}
}

func (in inputs) assemble(rounding string, exact []*big.Rat, pick capitalPicker) ([]Instalment, error) {
	balance := new(big.Rat).SetInt64(in.minor)
	remaining := in.minor
	var previous int64
	instalments := make([]Instalment, 0, in.count)
	for i, exactCapital := range exact {
		interestExact := new(big.Rat).Mul(balance, in.rate)
		interest, err := in.zero.RoundMinorUnits(interestExact, rounding)
		if err != nil {
			return nil, err
		}
		capitalMinor := remaining
		if i < in.count-1 {
			capitalMinor, err = pick(i, exactCapital, remaining, previous)
			if err != nil {
				return nil, err
			}
		}
		remaining -= capitalMinor
		previous = capitalMinor
		capital, err := in.money(capitalMinor, rounding)
		if err != nil {
			return nil, err
		}
		instalments = append(instalments, Instalment{Capital: capital, Interest: interest})
		balance.Sub(balance, exactCapital)
	}
	return instalments, nil
}
