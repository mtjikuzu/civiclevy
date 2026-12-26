package charge

import (
	"errors"
	"math/big"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Penalty binds a rule to a dated rate lookup and a currency. Fixed and
// daily rates are in major units. Percentage rates are decimal shares.
type Penalty struct {
	Rule     domain.PenaltyRule
	RateOn   func(day string) (domain.Decimal, error)
	Currency string
	Scale    int
	Rounding string
}

// Facts covers an inclusive range of chargeable ISO dates. From is the
// evaluation day for one-off penalties. PriorLateFilings excludes this filing.
type Facts struct {
	From, Through    string
	TaxMinor         int64
	PriorLateFilings int
}

// Result distinguishes relief and reaching the cap from an ordinary charge.
type Result struct {
	Amount           domain.Money
	Capped, Relieved bool
}

// Calculate sums exact charges, applies the cap, then rounds once.
func (p Penalty) Calculate(f Facts) (Result, error) {
	if err := p.Rule.Validate(p.Scale); err != nil {
		return Result{}, err
	}
	start, err := time.Parse(time.DateOnly, f.From)
	if err != nil {
		return Result{}, err
	}
	end, err := time.Parse(time.DateOnly, f.Through)
	if err != nil || end.Before(start) || f.TaxMinor < 0 || f.PriorLateFilings < 0 || p.RateOn == nil {
		return Result{}, errors.New("invalid penalty inputs")
	}
	zero, err := domain.NewMoney(p.Currency, p.Scale, 0)
	if err != nil {
		return Result{}, err
	}
	if f.PriorLateFilings < p.Rule.WaiveFirst {
		return Result{Amount: zero, Relieved: true}, nil
	}
	total, err := p.total(start, end, f.TaxMinor)
	if err != nil {
		return Result{}, err
	}
	limit := p.limit(f.TaxMinor)
	capped := total.Cmp(limit) >= 0
	if capped {
		total = limit
	}
	amount, err := zero.RoundMinorUnits(total, p.Rounding)
	if err != nil {
		return Result{}, err
	}
	return Result{Amount: amount, Capped: capped}, nil
}

func (p Penalty) total(start, end time.Time, tax int64) (*big.Rat, error) {
	basis := new(big.Rat).SetInt64(tax)
	months, days := 0, 0
	switch p.Rule.Formula {
	case domain.PerDayLate:
		days = 1
		fallthrough
	case domain.Fixed:
		basis.SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(p.Scale)), nil))
	case domain.PercentOfTax:
		// One rate applied to the supplied tax on the evaluation day.
	case domain.PercentPerMonthUnpaid:
		// A partial first month also uses the rate on the calendar first.
		start = start.AddDate(0, 0, 1-start.Day())
		months = 1
	}
	total := new(big.Rat)
	for day := start; !day.After(end); day = day.AddDate(0, months, days) {
		rate, err := p.RateOn(day.Format(time.DateOnly))
		if err != nil {
			return nil, err
		}
		r, ok := new(big.Rat).SetString(rate.String())
		if !ok {
			return nil, errors.New("missing penalty rate")
		}
		total.Add(total, r)
		if months == 0 && days == 0 {
			break
		}
	}
	return total.Mul(total, basis), nil
}

// The rule has already been validated at this scale.
func (p Penalty) limit(tax int64) *big.Rat {
	if p.Rule.CapAmount != "" {
		_, minor, _ := domain.ParseMoneyInput(p.Rule.CapAmount, p.Scale)
		return new(big.Rat).SetInt64(minor)
	}
	ratio, _ := new(big.Rat).SetString(p.Rule.CapRatio)
	return ratio.Mul(ratio, new(big.Rat).SetInt64(tax))
}

// Cap returns the rounded maximum for an officer-specified penalty without
// evaluating rates or first-time relief.
func (p Penalty) Cap(taxMinor int64) (domain.Money, error) {
	if err := p.Rule.Validate(p.Scale); err != nil {
		return domain.Money{}, err
	}
	if taxMinor < 0 {
		return domain.Money{}, errors.New("negative penalty basis")
	}
	zero, err := domain.NewMoney(p.Currency, p.Scale, 0)
	if err != nil {
		return domain.Money{}, err
	}
	return zero.RoundMinorUnits(p.limit(taxMinor), p.Rounding)
}
