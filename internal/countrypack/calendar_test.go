package countrypack

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func calendarDay(month time.Month, day int) time.Time {
	return time.Date(2027, month, day, 0, 0, 0, 0, time.UTC)
}

func TestF0hShiftToBusinessDay(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	calendar := StatutoryCalendar{
		System:         "gregorian",
		Weekdays:       []time.Weekday{time.Monday, time.Tuesday, time.Wednesday, time.Thursday, time.Friday},
		Holidays:       []string{"2027-02-19", "2027-02-22"},
		ShiftDirection: ShiftNext,
	}
	tests := []struct {
		name      string
		at        time.Time
		direction ShiftDirection
		want      time.Time
	}{
		{"weekend next", calendarDay(time.March, 20), ShiftNext, calendarDay(time.March, 22)},
		{"weekend previous", calendarDay(time.March, 20), ShiftPrevious, calendarDay(time.March, 19)},
		{"saturday before monday holiday next", calendarDay(time.February, 20), ShiftNext, calendarDay(time.February, 23)},
		{"saturday before monday holiday previous", calendarDay(time.February, 20), ShiftPrevious, calendarDay(time.February, 18)},
		{"friday holiday next", calendarDay(time.February, 19), ShiftNext, calendarDay(time.February, 23)},
		{"monday holiday next", calendarDay(time.February, 22), ShiftNext, calendarDay(time.February, 23)},
		{"monday holiday previous", calendarDay(time.February, 22), ShiftPrevious, calendarDay(time.February, 18)},
		{"business day unchanged next", calendarDay(time.February, 24), ShiftNext, calendarDay(time.February, 24)},
		{"business day unchanged previous", calendarDay(time.February, 24), ShiftPrevious, calendarDay(time.February, 24)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := calendar.ShiftToBusinessDay(tc.at, tc.direction)
			if err != nil {
				t.Fatalf("ShiftToBusinessDay = %v, want %v", err, tc.want)
			}
			if !got.Equal(tc.want) {
				t.Fatalf("ShiftToBusinessDay = %s, want %s", got.Format(time.DateOnly), tc.want.Format(time.DateOnly))
			}
		})
	}
}

func TestF0hSaturdayWithMondayHolidayUsesTuesdayAndFriday(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("Default = %v", err)
	}
	if !slices.Equal(pack.Processing.Deadlines.Weekdays, pack.Calendar.Weekdays) ||
		!slices.Equal(pack.Processing.Deadlines.Holidays, pack.Calendar.Holidays) {
		t.Fatal("processing deadlines do not share the top-level calendar lists")
	}
	calendar := pack.Calendar
	calendar.Holidays = []string{"2027-02-22"}
	saturday := calendarDay(time.February, 20)
	next, err := calendar.ShiftToBusinessDay(saturday, ShiftNext)
	if err != nil || !next.Equal(calendarDay(time.February, 23)) {
		t.Fatalf("next = %s, err = %v, want 2027-02-23", next.Format(time.DateOnly), err)
	}
	previous, err := calendar.ShiftToBusinessDay(saturday, ShiftPrevious)
	if err != nil || !previous.Equal(calendarDay(time.February, 19)) {
		t.Fatalf("previous = %s, err = %v, want 2027-02-19", previous.Format(time.DateOnly), err)
	}
	fromPack, err := pack.ShiftToBusinessDay(calendarDay(time.February, 20), ShiftPrevious)
	if err != nil || !fromPack.Equal(calendarDay(time.February, 19)) {
		t.Fatalf("pack previous = %s, err = %v, want 2027-02-19", fromPack.Format(time.DateOnly), err)
	}
}

func TestF0hShiftIsBoundedAndRejectsUnknownDirection(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	broken := StatutoryCalendar{System: "gregorian", ShiftDirection: ShiftNext}
	_, err := broken.ShiftToBusinessDay(calendarDay(time.February, 20), ShiftNext)
	if !errors.Is(err, ErrNoBusinessDay) {
		t.Fatalf("broken calendar shift error = %v, want %v", err, ErrNoBusinessDay)
	}
	calendar := StatutoryCalendar{
		System:         "gregorian",
		Weekdays:       []time.Weekday{time.Monday, time.Tuesday, time.Wednesday, time.Thursday, time.Friday},
		ShiftDirection: ShiftNext,
	}
	_, err = calendar.ShiftToBusinessDay(calendarDay(time.February, 20), ShiftDirection("sideways"))
	if !errors.Is(err, ErrUnknownShiftDirection) {
		t.Fatalf("unknown direction error = %v, want %v", err, ErrUnknownShiftDirection)
	}
}

func TestF0hInvalidCalendarFailsLoadNamingCalendar(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	longRun := make([]any, 0, 15)
	for offset := range 15 {
		longRun = append(longRun, calendarDay(time.February, 17).AddDate(0, 0, offset).Format(time.DateOnly))
	}
	tests := []struct {
		name   string
		mutate func(m map[string]any)
	}{
		{"unsupported system", func(m map[string]any) {
			set(obj(m, "calendar"), "system", "julian")
		}},
		{"no working weekday", func(m map[string]any) {
			set(obj(m, "calendar"), "weekdays", []any{})
		}},
		{"out of range weekday", func(m map[string]any) {
			set(obj(m, "calendar"), "weekdays", []any{7})
		}},
		{"repeated weekday", func(m map[string]any) {
			set(obj(m, "calendar"), "weekdays", []any{1, 1})
		}},
		{"missing holidays", func(m map[string]any) {
			set(obj(m, "calendar"), "holidays", nil)
		}},
		{"invalid holiday", func(m map[string]any) {
			set(obj(m, "calendar"), "holidays", []any{"2026-02-30"})
		}},
		{"repeated holiday", func(m map[string]any) {
			set(obj(m, "calendar"), "holidays", []any{"2026-01-01", "2026-01-01"})
		}},
		{"unknown shift direction", func(m map[string]any) {
			set(obj(m, "calendar"), "shiftDirection", "sideways")
		}},
		{"too many consecutive non-business days", func(m map[string]any) {
			set(obj(m, "calendar"), "holidays", longRun)
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, tc.mutate)
			if err == nil {
				t.Fatal("load = nil, want error naming calendar")
			}
			if !strings.Contains(err.Error(), "calendar") {
				t.Fatalf("error %q does not name calendar", err)
			}
		})
	}
}

func TestF0hBusinessDaysCountsInclusiveRange(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	calendar := StatutoryCalendar{
		System:         "gregorian",
		Weekdays:       []time.Weekday{time.Monday, time.Tuesday, time.Wednesday, time.Thursday, time.Friday},
		Holidays:       []string{"2027-02-22"},
		ShiftDirection: ShiftNext,
	}
	tests := []struct {
		name       string
		start, end time.Time
		want       int
	}{
		{"friday to tuesday with monday holiday", calendarDay(time.February, 19), calendarDay(time.February, 23), 2},
		{"friday to holiday monday", calendarDay(time.February, 19), calendarDay(time.February, 22), 1},
		{"same business day", calendarDay(time.February, 23), calendarDay(time.February, 23), 1},
		{"same weekend day", calendarDay(time.February, 20), calendarDay(time.February, 20), 0},
		{"weekend only", calendarDay(time.February, 20), calendarDay(time.February, 21), 0},
		{"reversed range", calendarDay(time.February, 23), calendarDay(time.February, 19), 0},
		{
			name:  "times use UTC date",
			start: time.Date(2027, time.February, 19, 23, 0, 0, 0, time.UTC),
			end:   time.Date(2027, time.February, 23, 1, 0, 0, 0, time.UTC),
			want:  2,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := calendar.BusinessDays(tc.start, tc.end); got != tc.want {
				t.Fatalf("BusinessDays = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestF0hBusinessDaysHonoursWeekdays(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	calendar := StatutoryCalendar{
		System:         "gregorian",
		Weekdays:       []time.Weekday{time.Sunday, time.Monday, time.Tuesday, time.Wednesday, time.Thursday},
		Holidays:       []string{},
		ShiftDirection: ShiftNext,
	}
	if got := calendar.BusinessDays(calendarDay(time.February, 19), calendarDay(time.February, 23)); got != 3 {
		t.Fatalf("BusinessDays = %d, want 3", got)
	}
}

func TestF0hPackBusinessDaysUsesSharedCalendar(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	pack, err := loadMutated(t, func(m map[string]any) {
		set(obj(m, "calendar"), "holidays", []any{"2027-02-22"})
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := pack.BusinessDays(calendarDay(time.February, 19), calendarDay(time.February, 23)); got != 2 {
		t.Fatalf("pack BusinessDays = %d, want 2", got)
	}
	if !slices.Equal(pack.Processing.Deadlines.Holidays, pack.Calendar.Holidays) {
		t.Fatal("pack deadlines and calendar holidays differ")
	}
}

func TestF0hCalendarRunAtBoundIsAccepted(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	holidays := make([]any, 0, MaxConsecutiveNonBusinessDays)
	for offset := range MaxConsecutiveNonBusinessDays {
		holidays = append(holidays, calendarDay(time.February, 17).AddDate(0, 0, offset).Format(time.DateOnly))
	}
	pack, err := loadMutated(t, func(m map[string]any) {
		set(obj(m, "calendar"), "holidays", holidays)
	})
	if err != nil {
		t.Fatalf("load calendar at bound = %v, want nil", err)
	}
	next, err := pack.ShiftToBusinessDay(calendarDay(time.February, 17), ShiftNext)
	if err != nil || !next.Equal(calendarDay(time.March, 3)) {
		t.Fatalf("shift across bounded run = %s, err = %v, want 2027-03-03", next.Format(time.DateOnly), err)
	}
}
