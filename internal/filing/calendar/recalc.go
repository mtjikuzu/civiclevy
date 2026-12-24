package calendar

import (
	"fmt"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

// RecalculateDueDate recomputes an obligation's stored effective due dates
// when the pack calendar changes. The statutory due date never moves. Without
// an extension the returned effective date is the new business-day shift of
// the statutory date. With an extension the extension length is measured from
// the stored dates and applied to the new base due date, then shifted to a
// business day. The second return value is the new extended due date, empty
// when the obligation is not extended.
func RecalculateDueDate(statutory, effective, extended string, cal countrypack.StatutoryCalendar) (string, string, error) {
	base, err := EffectiveDueDate(statutory, cal)
	if err != nil {
		return "", "", err
	}
	if extended == "" {
		return base, "", nil
	}
	length, effectiveIsBase, err := extensionLength(statutory, effective, extended)
	if err != nil {
		return "", "", err
	}
	baseDay, err := parseDay(base)
	if err != nil {
		return "", "", err
	}
	target := baseDay.AddDate(0, 0, length)
	shifted, err := cal.ShiftToBusinessDay(target, cal.ShiftDirection)
	if err != nil {
		return "", "", fmt.Errorf("filing calendar: shift extended due date %s: %w",
			target.Format(dayLayout), err)
	}
	newExtended := shifted.Format(dayLayout)
	if effectiveIsBase {
		return base, newExtended, nil
	}
	return newExtended, newExtended, nil
}

func extensionLength(statutory, effective, extended string) (int, bool, error) {
	extendedDay, err := parseDay(extended)
	if err != nil {
		return 0, false, err
	}
	baseValue := effective
	effectiveIsBase := effective != extended
	if !effectiveIsBase {
		baseValue = statutory
	}
	baseDay, err := parseDay(baseValue)
	if err != nil {
		return 0, false, err
	}
	length := daysBetween(baseDay, extendedDay)
	if length < 0 {
		return 0, false, fmt.Errorf("filing calendar: extended due date %s is before %s", extended, baseValue)
	}
	return length, effectiveIsBase, nil
}

func daysBetween(from, to time.Time) int {
	return int(to.Sub(from) / (24 * time.Hour))
}
