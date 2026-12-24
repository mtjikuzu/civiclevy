package calendar_test

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing/calendar"
)

func TestF2eRecalculatesEffectiveDueDateAfterHolidayChange(t *testing.T) {
	t.Parallel()
	cal := testCalendar()
	cal.Holidays = []string{"2027-01-20", "2027-02-22"}
	effective, extended, err := calendar.RecalculateDueDate("2027-02-20", "2027-02-22", "", cal)
	if err != nil {
		t.Fatal(err)
	}
	if effective != "2027-02-23" || extended != "" {
		t.Fatalf("recalculated dates = %s/%q, want 2027-02-23 and no extension", effective, extended)
	}
}

func TestF2eMovesEarlierWhenHolidayIsRemoved(t *testing.T) {
	t.Parallel()
	cal := testCalendar()
	effective, extended, err := calendar.RecalculateDueDate("2027-02-20", "2027-02-23", "", cal)
	if err != nil {
		t.Fatal(err)
	}
	if effective != "2027-02-22" || extended != "" {
		t.Fatalf("recalculated dates = %s/%q, want 2027-02-22", effective, extended)
	}
}

func TestF2eRecomputesExtendedDueDateFromItsLength(t *testing.T) {
	t.Parallel()
	cal := testCalendar()
	cal.Holidays = []string{"2027-02-22", "2027-02-24"}
	cases := []struct {
		name          string
		statutory     string
		effective     string
		extended      string
		wantEffective string
		wantExtended  string
	}{
		{
			name: "effective stores base due date", statutory: "2027-02-20",
			effective: "2027-02-22", extended: "2027-03-24",
			wantEffective: "2027-02-23", wantExtended: "2027-03-25",
		},
		{
			name: "effective stores extended due date", statutory: "2027-02-24",
			effective: "2027-03-26", extended: "2027-03-26",
			wantEffective: "2027-03-29", wantExtended: "2027-03-29",
		},
		{
			name: "extension lands on a weekend", statutory: "2027-02-20",
			effective: "2027-02-22", extended: "2027-03-26",
			wantEffective: "2027-02-23", wantExtended: "2027-03-29",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			effective, extended, err := calendar.RecalculateDueDate(
				tc.statutory, tc.effective, tc.extended, cal)
			if err != nil {
				t.Fatal(err)
			}
			if effective != tc.wantEffective || extended != tc.wantExtended {
				t.Fatalf("recalculated dates = %s/%s, want %s/%s",
					effective, extended, tc.wantEffective, tc.wantExtended)
			}
		})
	}
}

func TestF2eRecalculatePreservesPreviousShiftDirection(t *testing.T) {
	t.Parallel()
	cal := testCalendar()
	cal.ShiftDirection = countrypack.ShiftPrevious
	cal.Holidays = []string{"2027-02-22"}
	effective, extended, err := calendar.RecalculateDueDate("2027-02-20", "2027-02-19", "", cal)
	if err != nil {
		t.Fatal(err)
	}
	if effective != "2027-02-19" || extended != "" {
		t.Fatalf("recalculated dates = %s/%q, want 2027-02-19", effective, extended)
	}
}

func TestF2eRecalculateRefusesMalformedStoredDates(t *testing.T) {
	t.Parallel()
	cal := testCalendar()
	cases := []struct {
		name                           string
		statutory, effective, extended string
	}{
		{name: "bad statutory", statutory: "2027-02-30", effective: "2027-02-22"},
		{name: "bad extended", statutory: "2027-02-20", effective: "2027-02-22", extended: "2027-13-01"},
		{name: "bad effective base", statutory: "2027-02-20", effective: "bad", extended: "2027-03-24"},
		{name: "extended before base", statutory: "2027-02-20", effective: "2027-02-22", extended: "2027-02-01"},
		{name: "extended before statutory", statutory: "2027-03-30", effective: "2027-03-24", extended: "2027-03-24"},
		{name: "unknown shift direction", statutory: "2027-02-20", effective: "2027-02-22", extended: "2027-03-24"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cal := cal
			if tc.name == "unknown shift direction" {
				cal.ShiftDirection = "sideways"
			}
			effective, extended, err := calendar.RecalculateDueDate(
				tc.statutory, tc.effective, tc.extended, cal)
			if err == nil {
				t.Fatalf("got %q/%q and nil error, want refusal", effective, extended)
			}
			if effective != "" || extended != "" {
				t.Fatalf("refusal returned %q/%q", effective, extended)
			}
		})
	}
}

func TestF2eRecalculateZeroLengthExtensionStaysOnBase(t *testing.T) {
	t.Parallel()
	cal := testCalendar()
	effective, extended, err := calendar.RecalculateDueDate("2027-02-23", "2027-02-23", "2027-02-23", cal)
	if err != nil {
		t.Fatal(err)
	}
	if effective != "2027-02-23" || extended != "2027-02-23" {
		t.Fatalf("recalculated dates = %s/%s, want 2027-02-23/2027-02-23", effective, extended)
	}
}
