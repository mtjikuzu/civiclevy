package payments

import (
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

// Refund intake modes and day kinds configured by the country pack.
const (
	RefundIntakeClaim      = countrypack.RefundIntakeClaim
	RefundIntakeAssessment = countrypack.RefundIntakeAssessment
	RefundDayKindCalendar  = countrypack.RefundDayKindCalendar
	RefundDayKindWorking   = countrypack.RefundDayKindWorking
)

// RefundPolicy is the refund policy for one tax type as Payments reads it.
type RefundPolicy struct {
	TaxType                string
	IntakeMode             string
	PayoutFloorMinor       int64
	LimitDays              int
	DayKind                string
	PauseReasons           []string
	InformationRequestDays int
}

// RefundPolicyFor returns the pack's refund policy for taxType. It reports
// false when the tax type has no configured refund policy.
func RefundPolicyFor(pack *countrypack.Pack, taxType string) (RefundPolicy, bool, error) {
	if pack == nil {
		return RefundPolicy{}, false, nil
	}
	configured, ok := pack.RefundTaxPolicy(taxType)
	if !ok {
		return RefundPolicy{}, false, nil
	}
	floor, err := pack.RefundPayoutFloorMinor(taxType)
	if err != nil {
		return RefundPolicy{}, false, err
	}
	return RefundPolicy{
		TaxType:                taxType,
		IntakeMode:             configured.IntakeMode,
		PayoutFloorMinor:       floor,
		LimitDays:              configured.LimitDays,
		DayKind:                configured.DayKind,
		PauseReasons:           append([]string(nil), pack.Payments.Refunds.PauseReasons...),
		InformationRequestDays: pack.Payments.Refunds.InformationRequestDays,
	}, true, nil
}

// DaysBetween counts days from start to end inclusive under the policy's day
// kind. Working days use the pack's shared statutory calendar.
func (r RefundPolicy) DaysBetween(pack *countrypack.Pack, start, end time.Time) int {
	if r.DayKind == RefundDayKindWorking {
		if pack == nil {
			return 0
		}
		return pack.Calendar.BusinessDays(start, end)
	}
	return calendarDaysBetween(start, end)
}

func calendarDaysBetween(start, end time.Time) int {
	from := dateOnlyUTC(start)
	to := dateOnlyUTC(end)
	if to.Before(from) {
		return 0
	}
	return int(to.Sub(from)/(24*time.Hour)) + 1
}

func dateOnlyUTC(at time.Time) time.Time {
	at = at.UTC()
	return time.Date(at.Year(), at.Month(), at.Day(), 0, 0, 0, 0, time.UTC)
}
