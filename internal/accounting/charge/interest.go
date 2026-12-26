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
type PrincipalPeriod struct {
	From, Until string
	Unpaid      domain.Money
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
	if err := validateInterestRates(rates); err != nil {
		return domain.Money{}, err
	}
	unit := principal[0].Unpaid
	total := new(big.Rat)
	next := principal[0].From
	for _, period := range principal {
		if period.From != next || period.Unpaid.MinorUnits() < 0 || period.Until <= period.From {
			return domain.Money{}, ErrPrincipal
		}
		if _, err := unit.Compare(period.Unpaid); err != nil {
			return domain.Money{}, err
		}
		var err error
		rates, err = accruePeriod(total, period, rates, count)
		if err != nil {
			return domain.Money{}, err
		}
		next = period.Until
	}
	return unit.RoundMinorUnits(total, rounding)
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

// Keep the current rate for the next principal period if it straddles the
// boundary. Each iteration consumes a rate or finishes the period.
func accruePeriod(total *big.Rat, period PrincipalPeriod, rates []InterestRate, count DayCount) ([]InterestRate, error) {
	from := period.From
	for from < period.Until {
		if len(rates) == 0 || rates[0].From > from {
			return nil, ErrInterestRate
		}
		rate := rates[0]
		if rate.Until != "" && rate.Until <= from {
			rates = rates[1:]
			continue
		}
		until := period.Until
		if rate.Until != "" {
			until = min(until, rate.Until)
		}
		fraction, err := count.yearFraction(from, until)
		if err != nil {
			return nil, err
		}
		annual, ok := new(big.Rat).SetString(rate.Annual.String())
		if !ok {
			return nil, ErrInterestRate
		}
		interest := new(big.Rat).SetInt64(period.Unpaid.MinorUnits())
		interest.Mul(interest, annual).Mul(interest, fraction)
		total.Add(total, interest)
		from = until
	}
	return rates, nil
}

func (count DayCount) yearFraction(from, until string) (*big.Rat, error) {
	start, err := time.Parse(time.DateOnly, from)
	if err != nil {
		return nil, ErrPrincipal
	}
	end, err := time.Parse(time.DateOnly, until)
	if err != nil {
		return nil, ErrPrincipal
	}
	// Parse date labels at UTC midnight so clock changes cannot alter the count.
	days := (end.Unix() - start.Unix()) / 86400
	switch count {
	case Act365:
		return big.NewRat(days, 365), nil
	case Act360:
		return big.NewRat(days, 360), nil
	case Thirty360:
		return big.NewRat(day360(end)-day360(start), 360), nil
	default:
		return nil, ErrDayCount
	}
}

// Clamp each endpoint independently (30E/360) so day counts add across
// arbitrary splits, including a change on the 31st.
func day360(date time.Time) int64 {
	year, month, day := date.Date()
	return int64(year)*360 + int64(month)*30 + int64(min(day, 30))
}
