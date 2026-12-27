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

// ErrPenaltyPeriod identifies invalid principal period inputs.
var ErrPenaltyPeriod = errors.New("invalid penalty periods")

// PenaltyPeriod gives the unpaid tax during an inclusive range [From, Until)
// of pack-local days. Stopped is true when a hold stops the penalty. HeldMinor
// is the part of Unpaid a hold excludes on a stated slice.
type PenaltyPeriod struct {
	From, Until string
	Unpaid      domain.Money
	Stopped     bool
	HeldMinor   int64
}

// MonthlyPenalty evaluates percent_per_month_unpaid over a principal timeline
// through an inclusive day. Each calendar month begun with unpaid tax adds the
// rate in force on its first day applied to the unpaid tax at the later of that
// day and the first period's start. Exact charges are summed, capped once on
// the first period's unpaid tax, and rounded once.
func (p Penalty) MonthlyPenalty(periods []PenaltyPeriod, through string) (Result, error) {
	if err := p.Rule.Validate(p.Scale); err != nil {
		return Result{}, err
	}
	start, err := time.Parse(time.DateOnly, through)
	if err != nil || p.RateOn == nil || len(periods) == 0 {
		return Result{}, errors.New("invalid penalty inputs")
	}
	zero, err := domain.NewMoney(p.Currency, p.Scale, 0)
	if err != nil {
		return Result{}, err
	}
	due, err := p.validPeriods(zero, periods)
	if err != nil {
		return Result{}, err
	}
	if start.Before(due) {
		return Result{Amount: zero}, nil
	}
	total, err := p.monthlyTotal(periods, due, start)
	if err != nil {
		return Result{}, err
	}
	limit := p.limit(periods[0].Unpaid.MinorUnits())
	capped := total.Sign() > 0 && total.Cmp(limit) >= 0
	if capped {
		total = limit
	}
	amount, err := zero.RoundMinorUnits(total, p.Rounding)
	if err != nil {
		return Result{}, err
	}
	return Result{Amount: amount, Capped: capped}, nil
}

func (p Penalty) validPeriods(zero domain.Money, periods []PenaltyPeriod) (time.Time, error) {
	if p.Rule.Formula != domain.PercentPerMonthUnpaid {
		return time.Time{}, errors.New("expected a monthly unpaid penalty")
	}
	due, err := time.Parse(time.DateOnly, periods[0].From)
	if err != nil {
		return time.Time{}, ErrPenaltyPeriod
	}
	for i, period := range periods {
		if i > 0 && period.From != periods[i-1].Until {
			return time.Time{}, ErrPenaltyPeriod
		}
		if err := validPenaltyPeriod(zero, period, i == len(periods)-1); err != nil {
			return time.Time{}, err
		}
	}
	return due, nil
}

func validPenaltyPeriod(zero domain.Money, period PenaltyPeriod, last bool) error {
	day, err := time.Parse(time.DateOnly, period.From)
	if err != nil || period.Unpaid.MinorUnits() < 0 ||
		period.HeldMinor < 0 || period.HeldMinor > period.Unpaid.MinorUnits() {
		return ErrPenaltyPeriod
	}
	if _, err := period.Unpaid.Compare(zero); err != nil {
		return err
	}
	if period.Until == "" {
		if !last {
			return ErrPenaltyPeriod
		}
		return nil
	}
	until, err := time.Parse(time.DateOnly, period.Until)
	if err != nil || !until.After(day) {
		return ErrPenaltyPeriod
	}
	return nil
}

func (p Penalty) monthlyTotal(periods []PenaltyPeriod, due, through time.Time) (*big.Rat, error) {
	dueDay := due.Format(time.DateOnly)
	total := new(big.Rat)
	for month := time.Date(due.Year(), due.Month(), 1, 0, 0, 0, 0, time.UTC); !month.After(through); month = month.AddDate(0, 1, 0) {
		first := month.Format(time.DateOnly)
		unpaid, stopped, ok := penaltyBasis(periods, max(first, dueDay))
		if !ok {
			return nil, ErrPenaltyPeriod
		}
		if stopped || unpaid == 0 {
			continue
		}
		rate, err := p.RateOn(first)
		if err != nil {
			return nil, err
		}
		r, ok := new(big.Rat).SetString(rate.String())
		if !ok {
			return nil, errors.New("missing penalty rate")
		}
		total.Add(total, r.Mul(r, new(big.Rat).SetInt64(unpaid)))
	}
	return total, nil
}

func penaltyBasis(periods []PenaltyPeriod, day string) (int64, bool, bool) {
	for _, period := range periods {
		if day >= period.From && (period.Until == "" || day < period.Until) {
			return period.Unpaid.MinorUnits() - period.HeldMinor, period.Stopped, true
		}
	}
	return 0, false, false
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
