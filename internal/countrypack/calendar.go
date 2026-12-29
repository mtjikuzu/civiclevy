package countrypack

import (
	"errors"
	"slices"
	"time"
)

// ShiftDirection names which way a non-business day moves.
type ShiftDirection string

const (
	// ShiftNext moves a non-business day to the next business day.
	ShiftNext ShiftDirection = "next"
	// ShiftPrevious moves a non-business day to the previous business day.
	ShiftPrevious ShiftDirection = "previous"
	// MaxConsecutiveNonBusinessDays is the longest run of consecutive
	// non-business days a pack may configure.
	MaxConsecutiveNonBusinessDays = 14
)

var (
	// ErrNoBusinessDay reports that no business day was found within the bound.
	ErrNoBusinessDay = errors.New("calendar: no business day within bound")
	// ErrUnknownShiftDirection reports an unrecognised shift direction.
	ErrUnknownShiftDirection = errors.New("calendar: unknown shift direction")
)

// StatutoryCalendar is the shared business-day calendar for the pack.
// Weekdays use time.Weekday numbering (Sunday is zero).
type StatutoryCalendar struct {
	System         string         `json:"system"`
	Weekdays       []time.Weekday `json:"weekdays"`
	Holidays       []string       `json:"holidays"`
	ShiftDirection ShiftDirection `json:"shiftDirection"`
}

func (c StatutoryCalendar) validate() error {
	if c.System != "gregorian" {
		return invalid("calendar.system", "unsupported calendar")
	}
	if err := validateWeekdays(c.Weekdays); err != nil {
		return err
	}
	if err := validateHolidays("calendar.holidays", c.Holidays); err != nil {
		return err
	}
	if c.ShiftDirection != ShiftNext && c.ShiftDirection != ShiftPrevious {
		return invalid("calendar.shiftDirection", "unknown shift direction")
	}
	return c.validateNonBusinessRun()
}

func validateWeekdays(days []time.Weekday) error {
	const setting = "calendar.weekdays"
	if len(days) == 0 {
		return invalid(setting, reasonImpossibleRange)
	}
	for i, day := range days {
		if day < time.Sunday || day > time.Saturday || slices.Contains(days[:i], day) {
			return invalid(setting, reasonImpossibleRange)
		}
	}
	return nil
}

func validateHolidays(setting string, days []string) error {
	if days == nil {
		return invalid(setting, "missing holiday calendar")
	}
	seen := make(map[string]bool, len(days))
	for _, day := range days {
		if _, err := time.Parse(time.DateOnly, day); err != nil || seen[day] {
			return invalid(setting, "invalid or repeated holiday")
		}
		seen[day] = true
	}
	return nil
}

func (c StatutoryCalendar) validateNonBusinessRun() error {
	working := [7]bool{}
	for _, day := range c.Weekdays {
		working[day] = true
	}
	if maxWeekdayNonBusinessRun(working) > MaxConsecutiveNonBusinessDays {
		return invalid("calendar", "too many consecutive non-business days")
	}
	holidays := make(map[string]bool, len(c.Holidays))
	for _, day := range c.Holidays {
		holidays[day] = true
	}
	isBusiness := func(day time.Time) bool {
		return working[day.Weekday()] && !holidays[day.Format(time.DateOnly)]
	}
	for _, raw := range c.Holidays {
		day, _ := time.Parse(time.DateOnly, raw)
		if exceedsNonBusinessBound(day, isBusiness) {
			return invalid("calendar", "too many consecutive non-business days")
		}
	}
	return nil
}

func exceedsNonBusinessBound(day time.Time, isBusiness func(time.Time) bool) bool {
	run := 1
	for previous := day.AddDate(0, 0, -1); !isBusiness(previous); previous = previous.AddDate(0, 0, -1) {
		run++
		if run > MaxConsecutiveNonBusinessDays {
			return true
		}
	}
	for next := day.AddDate(0, 0, 1); !isBusiness(next); next = next.AddDate(0, 0, 1) {
		run++
		if run > MaxConsecutiveNonBusinessDays {
			return true
		}
	}
	return false
}

func (p *Pack) shareCalendar() {
	p.Processing.Deadlines.Weekdays = p.Calendar.Weekdays
	p.Processing.Deadlines.Holidays = p.Calendar.Holidays
}

// ShiftToBusinessDay shifts at on the pack's shared statutory calendar.
func (p *Pack) ShiftToBusinessDay(at time.Time, direction ShiftDirection) (time.Time, error) {
	return p.Calendar.ShiftToBusinessDay(at, direction)
}

// BusinessDays counts the business days from start to end inclusive on the
// pack's shared statutory calendar.
func (p *Pack) BusinessDays(start, end time.Time) int {
	return p.Calendar.BusinessDays(start, end)
}

func maxWeekdayNonBusinessRun(working [7]bool) int {
	best, run := 0, 0
	day := time.Date(2024, time.January, 7, 0, 0, 0, 0, time.UTC)
	for range 14 {
		if working[day.Weekday()] {
			run = 0
		} else {
			run++
			if run > best {
				best = run
			}
		}
		day = day.AddDate(0, 0, 1)
	}
	return best
}

// BusinessDay reports whether the shared statutory calendar counts on this day.
func (c StatutoryCalendar) BusinessDay(at time.Time) bool {
	at = at.UTC()
	return slices.Contains(c.Weekdays, at.Weekday()) &&
		!slices.Contains(c.Holidays, at.Format(time.DateOnly))
}

// BusinessDays returns the number of business days from start to end
// inclusive on the shared statutory calendar.
func (c StatutoryCalendar) BusinessDays(start, end time.Time) int {
	from := dateOnlyUTC(start)
	to := dateOnlyUTC(end)
	if to.Before(from) {
		return 0
	}
	count := 0
	for day := from; !day.After(to); day = day.AddDate(0, 0, 1) {
		if c.BusinessDay(day) {
			count++
		}
	}
	return count
}

func dateOnlyUTC(at time.Time) time.Time {
	at = at.UTC()
	return time.Date(at.Year(), at.Month(), at.Day(), 0, 0, 0, 0, time.UTC)
}

// ShiftToBusinessDay returns at moved to the nearest business day in direction.
// A business day is returned unchanged. The search is bounded so a broken
// calendar cannot loop.
func (c StatutoryCalendar) ShiftToBusinessDay(at time.Time, direction ShiftDirection) (time.Time, error) {
	step := 1
	switch direction {
	case ShiftNext:
	case ShiftPrevious:
		step = -1
	default:
		return time.Time{}, ErrUnknownShiftDirection
	}
	day := at.UTC()
	for offset := 0; offset <= MaxConsecutiveNonBusinessDays; offset++ {
		if c.BusinessDay(day) {
			return day, nil
		}
		day = day.AddDate(0, 0, step)
	}
	return time.Time{}, ErrNoBusinessDay
}
