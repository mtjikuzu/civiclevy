package countrypack

import (
	"math"
	"slices"
	"time"
)

// RegistrationDeadlines counts business days on the pack's UTC calendar.
// Weekdays use time.Weekday numbering (Sunday is zero).
type RegistrationDeadlines struct {
	Review       int            `json:"review"`
	Correction   int            `json:"correction"`
	LegalOpinion int            `json:"legalOpinion"`
	Weekdays     []time.Weekday `json:"weekdays"`
	Holidays     []string       `json:"holidays"`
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
	const weekdays = "processing.deadlines.weekdays"
	if len(d.Weekdays) == 0 {
		return invalid(weekdays, reasonImpossibleRange)
	}
	for i, w := range d.Weekdays {
		if w < time.Sunday || w > time.Saturday || slices.Contains(d.Weekdays[:i], w) {
			return invalid(weekdays, reasonImpossibleRange)
		}
	}
	return validateHolidays(d.Holidays)
}

func validateHolidays(days []string) error {
	if days == nil {
		return invalid("processing.deadlines.holidays", "missing holiday calendar")
	}
	seen := make(map[string]bool, len(days))
	for _, day := range days {
		if _, err := time.Parse(time.DateOnly, day); err != nil || seen[day] {
			return invalid("processing.deadlines.holidays", "invalid or repeated holiday")
		}
		seen[day] = true
	}
	return nil
}

// BusinessDay reports whether registration processing counts on this date.
func (d RegistrationDeadlines) BusinessDay(at time.Time) bool {
	at = at.UTC()
	return slices.Contains(d.Weekdays, at.Weekday()) && !slices.Contains(d.Holidays, at.Format(time.DateOnly))
}
