package calendar

import (
	"fmt"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

const dayLayout = time.DateOnly

// Period is a filing period. Start is inclusive and End is exclusive; both
// are calendar days formatted YYYY-MM-DD.
type Period struct {
	Start string
	End   string
}

// Schedule describes the recurring periods to derive for one filing cadence.
// Every input is supplied by the caller; this package reads no clock and no
// store.
type Schedule struct {
	// Frequency is a pack cadence code: monthly, every_two_months, quarterly,
	// semi_annual or annual. The occasional and non_regular cadences have no
	// recurring periods.
	Frequency string
	// YearEnd is the fiscal year end as MM-DD. A 02-29 year end falls on
	// February's last day in common years.
	YearEnd string
	// EffectiveStart is the first liable day (inclusive), YYYY-MM-DD.
	EffectiveStart string
	// Through is the last day whose period is listed, YYYY-MM-DD. Periods
	// ending after Through are kept whole unless Cessation clips the final one.
	// It may be empty when Cessation is set.
	Through string
	// Cessation is the final liable day (inclusive), YYYY-MM-DD, or empty when
	// the schedule has no cessation. The final period ends the following day.
	Cessation string
}

// Bounds returns the recurring period containing day for a cadence and fiscal
// year end. The period is unclipped. An occasional or non-regular cadence
// returns the zero Period and no error.
func Bounds(day, frequency, yearEnd string) (Period, error) {
	months, valid := countrypack.CadenceMonths(frequency)
	if !valid {
		return Period{}, fmt.Errorf("filing calendar: unknown cadence %q", frequency)
	}
	parsed, err := parseDay(day)
	if err != nil {
		return Period{}, err
	}
	end, err := parseYearEnd(yearEnd)
	if err != nil {
		return Period{}, err
	}
	if months == 0 {
		return Period{}, nil
	}
	if months == 1 {
		start := time.Date(parsed.Year(), parsed.Month(), 1, 0, 0, 0, 0, time.UTC)
		return Period{
			Start: start.Format(dayLayout),
			End:   start.AddDate(0, 1, 0).Format(dayLayout),
		}, nil
	}
	start, fiscalEnd := fiscalYear(end, parsed)
	for offset := months - int(time.December); offset <= 0; offset += months {
		boundaryDate := fiscalBoundary(fiscalEnd, offset)
		boundary := boundaryDate.Format(dayLayout)
		if day < boundary {
			return Period{Start: start.Format(dayLayout), End: boundary}, nil
		}
		start = boundaryDate
	}
	return Period{}, fmt.Errorf("filing calendar: day %q outside fiscal year for year end %s", day, yearEnd)
}

// Periods lists recurring periods from the effective start through the list
// limit. The first period is clipped to EffectiveStart and the final period
// is clipped to Cessation when one is given. Occasional and non-regular
// cadences return no periods.
func Periods(schedule Schedule) ([]Period, error) {
	limits, err := scheduleLimits(schedule)
	if err != nil {
		return nil, err
	}
	if limits.months == 0 {
		return nil, nil
	}
	current, err := Bounds(schedule.EffectiveStart, schedule.Frequency, schedule.YearEnd)
	if err != nil {
		return nil, err
	}
	periods := make([]Period, 0, 12/limits.months)
	for current.Start <= limits.limit {
		clipped := Period{Start: max(current.Start, schedule.EffectiveStart), End: current.End}
		if limits.cessationEnd != "" && clipped.End > limits.cessationEnd {
			clipped.End = limits.cessationEnd
		}
		if clipped.Start >= clipped.End {
			return nil, fmt.Errorf("filing calendar: empty period at %s", clipped.Start)
		}
		periods = append(periods, clipped)
		next, err := Bounds(current.End, schedule.Frequency, schedule.YearEnd)
		if err != nil {
			return nil, err
		}
		if next.Start <= current.Start {
			return nil, fmt.Errorf("filing calendar: cadence did not advance past %s", current.Start)
		}
		current = next
	}
	return periods, nil
}

type periodLimits struct {
	months       int
	limit        string
	cessationEnd string
}

func scheduleLimits(schedule Schedule) (periodLimits, error) {
	months, valid := countrypack.CadenceMonths(schedule.Frequency)
	if !valid {
		return periodLimits{}, fmt.Errorf("filing calendar: unknown cadence %q", schedule.Frequency)
	}
	cessationDay, err := validateScheduleDays(schedule)
	if err != nil {
		return periodLimits{}, err
	}
	if months == 0 {
		return periodLimits{months: 0}, nil
	}
	if schedule.Cessation == "" && schedule.Through == "" {
		return periodLimits{}, fmt.Errorf("filing calendar: schedule needs a cessation or through day")
	}
	if err := validateScheduleOrder(schedule); err != nil {
		return periodLimits{}, err
	}
	limits := periodLimits{months: months, limit: listLimit(schedule)}
	if schedule.Cessation != "" {
		limits.cessationEnd = cessationDay.AddDate(0, 0, 1).Format(dayLayout)
	}
	return limits, nil
}

func validateScheduleDays(schedule Schedule) (time.Time, error) {
	if _, err := parseDay(schedule.EffectiveStart); err != nil {
		return time.Time{}, err
	}
	if _, err := parseYearEnd(schedule.YearEnd); err != nil {
		return time.Time{}, err
	}
	var cessation time.Time
	if schedule.Cessation != "" {
		parsed, err := parseDay(schedule.Cessation)
		if err != nil {
			return time.Time{}, err
		}
		cessation = parsed
	}
	if schedule.Through != "" {
		if _, err := parseDay(schedule.Through); err != nil {
			return time.Time{}, err
		}
	}
	return cessation, nil
}

func validateScheduleOrder(schedule Schedule) error {
	if schedule.Cessation != "" && schedule.Cessation < schedule.EffectiveStart {
		return fmt.Errorf("filing calendar: cessation %s before effective start %s", schedule.Cessation, schedule.EffectiveStart)
	}
	if schedule.Through != "" && schedule.Through < schedule.EffectiveStart {
		return fmt.Errorf("filing calendar: through %s before effective start %s", schedule.Through, schedule.EffectiveStart)
	}
	return nil
}

func listLimit(schedule Schedule) string {
	limit := schedule.Through
	if schedule.Cessation != "" && (limit == "" || schedule.Cessation < limit) {
		limit = schedule.Cessation
	}
	return limit
}

type yearEndDate struct {
	month time.Month
	day   int
}

func parseDay(value string) (time.Time, error) {
	if len(value) != len(dayLayout) {
		return time.Time{}, fmt.Errorf("filing calendar: invalid day %q", value)
	}
	day, err := time.Parse(dayLayout, value)
	if err != nil {
		return time.Time{}, fmt.Errorf("filing calendar: invalid day %q: %w", value, err)
	}
	return day, nil
}

func parseYearEnd(value string) (yearEndDate, error) {
	if len(value) != 5 {
		return yearEndDate{}, fmt.Errorf("filing calendar: invalid year end %q", value)
	}
	// 2024 admits 02-29 while still rejecting impossible month ends.
	parsed, err := time.Parse(dayLayout, "2024-"+value)
	if err != nil {
		return yearEndDate{}, fmt.Errorf("filing calendar: invalid year end %q: %w", value, err)
	}
	return yearEndDate{month: parsed.Month(), day: parsed.Day()}, nil
}

func (e yearEndDate) String() string {
	return fmt.Sprintf("%02d-%02d", e.month, e.day)
}

func (e yearEndDate) inYear(year int) time.Time {
	// A recurring leap day falls on February's last day in common years.
	if e.month == time.February && e.day == 29 {
		return time.Date(year, time.March, 0, 0, 0, 0, 0, time.UTC)
	}
	return time.Date(year, e.month, e.day, 0, 0, 0, 0, time.UTC)
}

func fiscalYear(end yearEndDate, day time.Time) (time.Time, time.Time) {
	monthDay := day.Format("01-02")
	yearEnd := end.String()
	oldYear, newYear := day.Year(), day.Year()
	if yearEnd >= monthDay {
		oldYear--
	}
	if yearEnd < monthDay {
		newYear++
	}
	return end.inYear(oldYear).AddDate(0, 0, 1), end.inYear(newYear)
}

func fiscalBoundary(end time.Time, offset int) time.Time {
	last := time.Date(end.Year(), end.Month()+time.Month(offset)+1, 0, 0, 0, 0, 0, time.UTC)
	if end.AddDate(0, 0, 1).Day() == 1 || end.Day() >= last.Day() {
		return last.AddDate(0, 0, 1)
	}
	return time.Date(last.Year(), last.Month(), end.Day()+1, 0, 0, 0, 0, time.UTC)
}
