// Package charge calculates amounts due from dated balances and policy.
package charge

import (
	"errors"
	"math/big"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// DayCount determines the numerator and year length of an interest fraction.
type DayCount string

// Supported pack day counts.
const (
	Act365    DayCount = "act_365"
	Act360    DayCount = "act_360"
	Thirty360 DayCount = "thirty_360"
)

// PrincipalPeriod gives unpaid tax from the inclusive From day to the
// exclusive Until day. Dates are pack-local calendar days in YYYY-MM-DD.
// HeldMinor is the part of Unpaid a hold excludes from accrual on a stated slice.
type PrincipalPeriod struct {
	From, Until string
	Unpaid      domain.Money
	HeldMinor   int64
}

// InterestRate applies on [From, Until). An empty Until is open-ended.
// Annual is the annual fraction, for example 0.12 for 12 percent.
type InterestRate struct {
	From, Until string
	Annual      domain.Decimal
}

// Errors identifying invalid calculation inputs.
var (
	ErrPrincipal    = errors.New("invalid unpaid tax timeline")
	ErrInterestRate = errors.New("invalid or missing interest rate")
	ErrDayCount     = errors.New("unsupported interest day count")
)

// SimpleInterest accrues over contiguous principal periods and a dated
// rate table, both in chronological order. Only the final total is rounded.
func SimpleInterest(principal []PrincipalPeriod, rates []InterestRate, count DayCount, rounding string) (domain.Money, error) {
	if len(principal) == 0 {
		return domain.Money{}, ErrPrincipal
	}
	unit := principal[0].Unpaid
	zero, err := unit.Sub(unit)
	if err != nil {
		return domain.Money{}, err
	}
	policy := InterestPolicy{DayCount: count, Rounding: rounding, Compounding: Simple}
	return Interest(principal, rates, policy, zero)
}

// Interest returns total interest due, including alreadyDue from outside this
// timeline. Pass zero for a full replay from the due date. Only interest earned
// on this timeline compounds. The first From is the due date and the last
// unpaid period ends at settlement or the calculation cutoff.
func Interest(principal []PrincipalPeriod, rates []InterestRate, policy InterestPolicy, alreadyDue domain.Money) (domain.Money, error) {
	result, err := EvaluateInterest(principal, rates, policy, alreadyDue)
	return result.Amount, err
}

// InterestResult reports total interest due and whether the policy cap applied.
type InterestResult struct {
	Amount domain.Money
	Capped bool
}

// EvaluateInterest returns total interest due and whether the cap applied.
func EvaluateInterest(principal []PrincipalPeriod, rates []InterestRate, policy InterestPolicy, alreadyDue domain.Money) (InterestResult, error) {
	if err := policy.validate(); err != nil {
		return InterestResult{}, err
	}
	if err := validateInterestRates(rates); err != nil {
		return InterestResult{}, err
	}
	if err := validatePrincipal(principal, alreadyDue); err != nil {
		return InterestResult{}, err
	}
	// Trailing settled days cannot extend grace or erase a pre-payment cap.
	for len(principal) > 1 && principal[len(principal)-1].Unpaid.MinorUnits() == 0 {
		principal = principal[:len(principal)-1]
	}
	last := principal[len(principal)-1]
	due, _ := time.Parse(time.DateOnly, principal[0].From)
	end, _ := time.Parse(time.DateOnly, last.Until)
	start := policy.start(due, end).Format(time.DateOnly)
	a := accrual{rates: rates, policy: policy}
	for _, period := range principal {
		period.From = max(period.From, start)
		if err := a.accruePeriod(period); err != nil {
			return InterestResult{}, err
		}
	}
	total := new(big.Rat).SetInt64(alreadyDue.MinorUnits())
	amount, capped, err := policy.cappedTotal(total.Add(total, &a.earned), last.Unpaid)
	return InterestResult{Amount: amount, Capped: capped}, err
}

func validatePrincipal(principal []PrincipalPeriod, alreadyDue domain.Money) error {
	if len(principal) == 0 || alreadyDue.MinorUnits() < 0 {
		return ErrPrincipal
	}
	next := principal[0].From
	if _, err := time.Parse(time.DateOnly, next); err != nil {
		return ErrPrincipal
	}
	for _, period := range principal {
		if period.From != next || period.Unpaid.MinorUnits() < 0 || period.Until <= period.From {
			return ErrPrincipal
		}
		if period.HeldMinor < 0 || period.HeldMinor > period.Unpaid.MinorUnits() {
			return ErrPrincipal
		}
		if _, err := time.Parse(time.DateOnly, period.Until); err != nil {
			return ErrPrincipal
		}
		if _, err := alreadyDue.Compare(period.Unpaid); err != nil {
			return err
		}
		next = period.Until
	}
	return nil
}

func validateInterestRates(rates []InterestRate) error {
	for i, row := range rates {
		if _, err := time.Parse(time.DateOnly, row.From); err != nil {
			return ErrInterestRate
		}
		if i > 0 && rates[i-1].Until != row.From {
			return ErrInterestRate
		}
		if row.Until != "" {
			if _, err := time.Parse(time.DateOnly, row.Until); err != nil || row.Until <= row.From {
				return ErrInterestRate
			}
		}
	}
	return nil
}

type accrual struct {
	rates               []InterestRate
	policy              InterestPolicy
	earned, capitalized big.Rat
}

// Each slice ends at a payment, rate change or (when compounding) month end.
// The capitalized balance stays fixed through every slice of the same month.
func (a *accrual) accruePeriod(period PrincipalPeriod) error {
	from := period.From
	for from < period.Until {
		if len(a.rates) == 0 || a.rates[0].From > from {
			return ErrInterestRate
		}
		rate := a.rates[0]
		if rate.Until != "" && rate.Until <= from {
			a.rates = a.rates[1:]
			continue
		}
		until := period.Until
		if rate.Until != "" {
			until = min(until, rate.Until)
		}
		annual, ok := new(big.Rat).SetString(rate.Annual.String())
		if !ok {
			return ErrInterestRate
		}
		// Timeline and rate boundaries have already been validated.
		start, _ := time.Parse(time.DateOnly, from)
		end, _ := time.Parse(time.DateOnly, until)
		a.accrueRate(period.Unpaid.MinorUnits()-period.HeldMinor, annual, start, end)
		from = until
	}
	return nil
}

func (a *accrual) accrueRate(chargeable int64, annual *big.Rat, start, end time.Time) {
	if a.policy.Compounding == Monthly {
		// Move to the first of the next month even when starting on the 31st.
		boundary := start.AddDate(0, 1, 1-start.Day())
		for !boundary.After(end) {
			a.addInterest(chargeable, annual, start, boundary)
			a.capitalized.Set(&a.earned)
			start = boundary
			boundary = boundary.AddDate(0, 1, 0)
		}
	}
	if start.Before(end) {
		a.addInterest(chargeable, annual, start, end)
	}
}

func (a *accrual) addInterest(chargeable int64, annual *big.Rat, start, end time.Time) {
	// A full hold also suspends interest on earlier capitalized earnings.
	if chargeable == 0 {
		return
	}
	interest := new(big.Rat).SetInt64(chargeable)
	interest.Add(interest, &a.capitalized)
	interest.Mul(interest, annual).Mul(interest, a.policy.DayCount.yearFraction(start, end))
	a.earned.Add(&a.earned, interest)
}

// DayFraction returns the exact year fraction of one calendar day under the convention.
func (count DayCount) DayFraction(day time.Time) (*big.Rat, error) {
	if count != Act365 && count != Act360 && count != Thirty360 {
		return nil, ErrDayCount
	}
	return count.yearFraction(day, day.AddDate(0, 0, 1)), nil
}

func (count DayCount) yearFraction(start, end time.Time) *big.Rat {
	// Dates are UTC midnights so clock changes cannot alter the count.
	days := (end.Unix() - start.Unix()) / 86400
	switch count {
	case Act365:
		return big.NewRat(days, 365)
	case Act360:
		return big.NewRat(days, 360)
	default: // Thirty360
		return big.NewRat(day360(end)-day360(start), 360)
	}
}

// Clamp each endpoint independently (30E/360) so day counts add across
// arbitrary splits, including a change on the 31st.
func day360(date time.Time) int64 {
	year, month, day := date.Date()
	return int64(year)*360 + int64(month)*30 + int64(min(day, 30))
}
