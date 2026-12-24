package calendar

import (
	"fmt"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

const (
	maxDueRuleDay    = 31
	maxDueRuleDays   = 366
	maxDueRuleMonths = 24
)

// DueDates holds the three dates computed for one return type and period.
type DueDates struct {
	OpensOn          string
	StatutoryDueDate string
	EffectiveDueDate string
}

// ComputeDueDates returns the filing window opening, statutory due date and
// business-day-shifted effective due date for a period under a return type.
func ComputeDueDates(period Period, returnType countrypack.ReturnType, cal countrypack.StatutoryCalendar) (DueDates, error) {
	opens, err := OpensOn(period, returnType.Opens)
	if err != nil {
		return DueDates{}, err
	}
	statutory, err := StatutoryDueDate(period, returnType.DueRule)
	if err != nil {
		return DueDates{}, err
	}
	effective, err := EffectiveDueDate(statutory, cal)
	if err != nil {
		return DueDates{}, err
	}
	return DueDates{OpensOn: opens, StatutoryDueDate: statutory, EffectiveDueDate: effective}, nil
}

// OpensOn returns the day a filing window opens for a period. period_end opens
// the day after the period ends; period_start opens on the first day.
func OpensOn(period Period, opens string) (string, error) {
	if err := validatePeriod(period); err != nil {
		return "", err
	}
	switch opens {
	case countrypack.ReturnOpenPeriodEnd:
		return period.End, nil
	case countrypack.ReturnOpenPeriodStart:
		return period.Start, nil
	default:
		return "", fmt.Errorf("filing calendar: unknown filing window opening %q", opens)
	}
}

// StatutoryDueDate returns the unshifted due day for a period. Period.End is
// exclusive, so the due rule reads the period's inclusive last day.
func StatutoryDueDate(period Period, rule countrypack.DueRule) (string, error) {
	if err := validatePeriod(period); err != nil {
		return "", err
	}
	end, err := parseDay(period.End)
	if err != nil {
		return "", err
	}
	due, err := applyDueRule(end.AddDate(0, 0, -1), rule)
	if err != nil {
		return "", err
	}
	return due.Format(dayLayout), nil
}

// EffectiveDueDate shifts a statutory due date to a business day on the pack's
// shared statutory calendar. The statutory date supplied by the caller is not
// modified.
func EffectiveDueDate(statutory string, cal countrypack.StatutoryCalendar) (string, error) {
	day, err := parseDay(statutory)
	if err != nil {
		return "", err
	}
	shifted, err := cal.ShiftToBusinessDay(day, cal.ShiftDirection)
	if err != nil {
		return "", fmt.Errorf("filing calendar: shift due date %s: %w", statutory, err)
	}
	return shifted.Format(dayLayout), nil
}

func validatePeriod(period Period) error {
	start, err := parseDay(period.Start)
	if err != nil {
		return err
	}
	end, err := parseDay(period.End)
	if err != nil {
		return err
	}
	if !end.After(start) {
		return fmt.Errorf("filing calendar: empty period %s..%s", period.Start, period.End)
	}
	return nil
}

func applyDueRule(periodEnd time.Time, rule countrypack.DueRule) (time.Time, error) {
	switch rule.Kind {
	case countrypack.DueRuleDayOfFollowingMonth:
		return followingMonthDue(periodEnd, rule)
	case countrypack.DueRuleDaysAfterPeriodEnd:
		return daysAfterPeriodEnd(periodEnd, rule)
	case countrypack.DueRuleMonthsAfterPeriodEnd:
		return monthsAfterPeriodEnd(periodEnd, rule)
	default:
		return time.Time{}, fmt.Errorf("filing calendar: unknown due-date rule %q", rule.Kind)
	}
}

func followingMonthDue(periodEnd time.Time, rule countrypack.DueRule) (time.Time, error) {
	if rule.Day < 1 || rule.Day > maxDueRuleDay || rule.Days != 0 || rule.Months != 0 {
		return time.Time{}, fmt.Errorf("filing calendar: invalid due-date rule parameters")
	}
	month := time.Date(periodEnd.Year(), periodEnd.Month()+1, 1, 0, 0, 0, 0, time.UTC)
	return dayInMonth(month.Year(), month.Month(), rule.Day), nil
}

func daysAfterPeriodEnd(periodEnd time.Time, rule countrypack.DueRule) (time.Time, error) {
	if rule.Days < 1 || rule.Days > maxDueRuleDays || rule.Day != 0 || rule.Months != 0 {
		return time.Time{}, fmt.Errorf("filing calendar: invalid due-date rule parameters")
	}
	return periodEnd.AddDate(0, 0, rule.Days), nil
}

func monthsAfterPeriodEnd(periodEnd time.Time, rule countrypack.DueRule) (time.Time, error) {
	if rule.Months < 1 || rule.Months > maxDueRuleMonths ||
		rule.Day < 1 || rule.Day > maxDueRuleDay || rule.Days != 0 {
		return time.Time{}, fmt.Errorf("filing calendar: invalid due-date rule parameters")
	}
	month := time.Date(periodEnd.Year(), periodEnd.Month()+time.Month(rule.Months), 1, 0, 0, 0, 0, time.UTC)
	return dayInMonth(month.Year(), month.Month(), rule.Day), nil
}

func dayInMonth(year int, month time.Month, day int) time.Time {
	last := time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
	if day > last {
		day = last
	}
	return time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
}
