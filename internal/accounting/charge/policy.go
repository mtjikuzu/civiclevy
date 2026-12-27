package charge

import (
	"errors"
	"math/big"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Compounding determines when accrued interest joins the base.
type Compounding string

// GraceStart selects the first chargeable day when the debt outlasts grace.
type GraceStart string

// Supported compounding and grace rules.
const (
	Simple  Compounding = "simple"
	Monthly Compounding = "monthly"

	DueDate    GraceStart = "due_date"
	EndOfGrace GraceStart = "end_of_grace"
)

// InterestPolicy specifies a liability's calculation rules. A nil CapRatio
// leaves interest uncapped. An explicit zero ratio allows no interest.
type InterestPolicy struct {
	DayCount      DayCount
	Rounding      string
	Compounding   Compounding
	GraceDays     int
	GraceRunsFrom GraceStart
	CapRatio      *domain.Decimal
}

// ErrInterestPolicy identifies invalid compounding, grace or cap settings.
var ErrInterestPolicy = errors.New("invalid interest policy")

func (p InterestPolicy) validate() error {
	if p.DayCount != Act365 && p.DayCount != Act360 && p.DayCount != Thirty360 {
		return ErrDayCount
	}
	if p.Compounding != Simple && p.Compounding != Monthly {
		return ErrInterestPolicy
	}
	if p.GraceDays < 0 || (p.GraceDays > 0 && p.GraceRunsFrom == "") {
		return ErrInterestPolicy
	}
	if p.GraceRunsFrom != "" && p.GraceRunsFrom != DueDate && p.GraceRunsFrom != EndOfGrace {
		return ErrInterestPolicy
	}
	return nil
}

// Grace always counts calendar days, even on the 30/360 convention.
// Compare elapsed days first so a large grace period cannot overflow AddDate.
func (p InterestPolicy) start(due, until time.Time) time.Time {
	if (until.Unix()-due.Unix())/86400 <= int64(p.GraceDays) {
		return until
	}
	if p.GraceRunsFrom == EndOfGrace {
		return due.AddDate(0, 0, p.GraceDays)
	}
	return due
}

func (p InterestPolicy) cappedTotal(total *big.Rat, unpaid domain.Money) (domain.Money, bool, error) {
	capped := false
	if p.CapRatio != nil {
		limit, ok := new(big.Rat).SetString(p.CapRatio.String())
		if !ok {
			return domain.Money{}, false, ErrInterestPolicy
		}
		limit.Mul(limit, new(big.Rat).SetInt64(unpaid.MinorUnits()))
		// Only whole minor units fit below a fractional statutory ceiling.
		whole := new(big.Int).Quo(limit.Num(), limit.Denom())
		limit.SetInt(whole)
		if total.Sign() > 0 && total.Cmp(limit) >= 0 {
			total = limit
			capped = true
		}
	}
	amount, err := unpaid.RoundMinorUnits(total, p.Rounding)
	return amount, capped, err
}
