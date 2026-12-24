package countrypack

import (
	"math"
	"slices"
	"time"
)

// RegistrationDeadlines counts business days on the pack's shared statutory
// calendar. Weekdays and holidays are copied from the top-level calendar at
// load; they are not pack settings of their own.
type RegistrationDeadlines struct {
	Review       int            `json:"review"`
	Correction   int            `json:"correction"`
	LegalOpinion int            `json:"legalOpinion"`
	Weekdays     []time.Weekday `json:"-"`
	Holidays     []string       `json:"-"`
}

func validBusinessDays(days int) bool {
	return days > 0 && int64(days) <= math.MaxInt64/int64(24*time.Hour)
}

func (d RegistrationDeadlines) validate() error {
	if !validBusinessDays(d.Review) {
		return invalid("processing.deadlines.review", reasonImpossibleRange)
	}
	if !validBusinessDays(d.Correction) {
		return invalid("processing.deadlines.correction", reasonImpossibleRange)
	}
	if !validBusinessDays(d.LegalOpinion) {
		return invalid("processing.deadlines.legalOpinion", reasonImpossibleRange)
	}
	return nil
}

// BusinessDay reports whether registration processing counts on this date.
func (d RegistrationDeadlines) BusinessDay(at time.Time) bool {
	at = at.UTC()
	return slices.Contains(d.Weekdays, at.Weekday()) && !slices.Contains(d.Holidays, at.Format(time.DateOnly))
}
