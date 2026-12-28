package calendar_test

import (
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing/calendar"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

type fixedClock time.Time

func (c fixedClock) Now() time.Time { return time.Time(c) }

func testCalendar() countrypack.StatutoryCalendar {
	return countrypack.StatutoryCalendar{
		System:         "gregorian",
		Weekdays:       []time.Weekday{time.Monday, time.Tuesday, time.Wednesday, time.Thursday, time.Friday},
		Holidays:       []string{"2026-01-01"},
		ShiftDirection: countrypack.ShiftNext,
	}
}

func referencePack(t *testing.T) *countrypack.Pack {
	t.Helper()
	pack, err := testpack.Default(fixedClock(time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatal(err)
	}
	return pack
}

func TestF0jVATMonthlyJunePeriodDueDateIs20July(t *testing.T) {
	t.Parallel()
	pack := referencePack(t)
	rt, ok := pack.ReturnType("vat_monthly")
	if !ok {
		t.Fatal("reference pack has no vat_monthly return type")
	}
	got, err := calendar.ComputeDueDates(calendar.Period{Start: "2026-06-01", End: "2026-07-01"}, rt, pack.Calendar)
	if err != nil {
		t.Fatal(err)
	}
	want := calendar.DueDates{
		OpensOn:          "2026-07-01",
		StatutoryDueDate: "2026-07-20",
		EffectiveDueDate: "2026-07-20",
	}
	if got != want {
		t.Fatalf("dates = %+v, want %+v", got, want)
	}
}

func TestF0jSaturdayDueDateWithMondayHolidayShiftsToTuesday(t *testing.T) {
	t.Parallel()
	cal := testCalendar()
	cal.Holidays = []string{"2027-02-22"}
	statutory := "2027-02-20"
	effective, err := calendar.EffectiveDueDate(statutory, cal)
	if err != nil {
		t.Fatal(err)
	}
	if effective != "2027-02-23" {
		t.Fatalf("effective due date = %s, want 2027-02-23", effective)
	}
	if statutory != "2027-02-20" {
		t.Fatalf("statutory due date changed to %s", statutory)
	}
	period := calendar.Period{Start: "2027-01-01", End: "2027-02-01"}
	due, err := calendar.StatutoryDueDate(period, countrypack.DueRule{Kind: countrypack.DueRuleDayOfFollowingMonth, Day: 20})
	if err != nil {
		t.Fatal(err)
	}
	if due != statutory {
		t.Fatalf("statutory due date = %s, want %s", due, statutory)
	}
}

func TestF0jStatutoryDueDateSupportsAllRuleKinds(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		period calendar.Period
		rule   countrypack.DueRule
		want   string
	}{
		{name: "following month june", period: calendar.Period{Start: "2026-06-01", End: "2026-07-01"},
			rule: countrypack.DueRule{Kind: countrypack.DueRuleDayOfFollowingMonth, Day: 20}, want: "2026-07-20"},
		{name: "following month december crosses year", period: calendar.Period{Start: "2026-12-01", End: "2027-01-01"},
			rule: countrypack.DueRule{Kind: countrypack.DueRuleDayOfFollowingMonth, Day: 20}, want: "2027-01-20"},
		{name: "following month clamps short february", period: calendar.Period{Start: "2027-01-01", End: "2027-02-01"},
			rule: countrypack.DueRule{Kind: countrypack.DueRuleDayOfFollowingMonth, Day: 31}, want: "2027-02-28"},
		{name: "following month clamps leap february", period: calendar.Period{Start: "2028-01-01", End: "2028-02-01"},
			rule: countrypack.DueRule{Kind: countrypack.DueRuleDayOfFollowingMonth, Day: 31}, want: "2028-02-29"},
		{name: "following month february day 30", period: calendar.Period{Start: "2026-01-01", End: "2026-02-01"},
			rule: countrypack.DueRule{Kind: countrypack.DueRuleDayOfFollowingMonth, Day: 30}, want: "2026-02-28"},
		{name: "days after period end first day", period: calendar.Period{Start: "2026-06-01", End: "2026-07-01"},
			rule: countrypack.DueRule{Kind: countrypack.DueRuleDaysAfterPeriodEnd, Days: 1}, want: "2026-07-01"},
		{name: "days after period end two weeks", period: calendar.Period{Start: "2026-06-01", End: "2026-07-01"},
			rule: countrypack.DueRule{Kind: countrypack.DueRuleDaysAfterPeriodEnd, Days: 15}, want: "2026-07-15"},
		{name: "months after period end annual", period: calendar.Period{Start: "2026-01-01", End: "2027-01-01"},
			rule: countrypack.DueRule{Kind: countrypack.DueRuleMonthsAfterPeriodEnd, Months: 6, Day: 30}, want: "2027-06-30"},
		{name: "months after period end clamps short month", period: calendar.Period{Start: "2026-01-01", End: "2026-02-01"},
			rule: countrypack.DueRule{Kind: countrypack.DueRuleMonthsAfterPeriodEnd, Months: 1, Day: 31}, want: "2026-02-28"},
		{name: "months after period end clamps leap february", period: calendar.Period{Start: "2028-01-01", End: "2028-02-01"},
			rule: countrypack.DueRule{Kind: countrypack.DueRuleMonthsAfterPeriodEnd, Months: 1, Day: 31}, want: "2028-02-29"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := calendar.StatutoryDueDate(tc.period, tc.rule)
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("statutory due date = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestF0jOpensOnPeriodEndOrStart(t *testing.T) {
	t.Parallel()
	period := calendar.Period{Start: "2026-12-01", End: "2027-01-01"}
	for _, tc := range []struct {
		opens string
		want  string
	}{
		{opens: countrypack.ReturnOpenPeriodEnd, want: "2027-01-01"},
		{opens: countrypack.ReturnOpenPeriodStart, want: "2026-12-01"},
	} {
		got, err := calendar.OpensOn(period, tc.opens)
		if err != nil {
			t.Fatal(err)
		}
		if got != tc.want {
			t.Fatalf("opens on = %s, want %s", got, tc.want)
		}
	}
}

func TestF0jEffectiveDueDateTracksCalendarDirection(t *testing.T) {
	t.Parallel()
	cal := testCalendar()
	cal.Holidays = []string{"2027-02-19", "2027-02-22"}
	cases := []struct {
		name      string
		statutory string
		direction countrypack.ShiftDirection
		want      string
	}{
		{name: "business day unchanged", statutory: "2027-02-24", direction: countrypack.ShiftNext, want: "2027-02-24"},
		{name: "weekend moves next", statutory: "2027-03-20", direction: countrypack.ShiftNext, want: "2027-03-22"},
		{name: "weekend moves previous", statutory: "2027-03-20", direction: countrypack.ShiftPrevious, want: "2027-03-19"},
		{name: "weekend and holidays move next", statutory: "2027-02-20", direction: countrypack.ShiftNext, want: "2027-02-23"},
		{name: "weekend and holidays move previous", statutory: "2027-02-20", direction: countrypack.ShiftPrevious, want: "2027-02-18"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cal := cal
			cal.ShiftDirection = tc.direction
			got, err := calendar.EffectiveDueDate(tc.statutory, cal)
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("effective due date = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestF0jDueDateRefusalsReturnNoPartialAnswer(t *testing.T) {
	t.Parallel()
	rule := countrypack.DueRule{Kind: countrypack.DueRuleDayOfFollowingMonth, Day: 20}
	cases := []struct {
		name  string
		check func() (string, error)
	}{
		{name: "empty period", check: func() (string, error) {
			return calendar.StatutoryDueDate(calendar.Period{Start: "2026-06-01", End: "2026-06-01"}, rule)
		}},
		{name: "invalid period start", check: func() (string, error) {
			return calendar.StatutoryDueDate(calendar.Period{Start: "2026-06-31", End: "2026-07-01"}, rule)
		}},
		{name: "invalid period end", check: func() (string, error) {
			return calendar.StatutoryDueDate(calendar.Period{Start: "2026-06-01", End: "2026-7-1"}, rule)
		}},
		{name: "unknown due rule", check: func() (string, error) {
			return calendar.StatutoryDueDate(calendar.Period{Start: "2026-06-01", End: "2026-07-01"}, countrypack.DueRule{Kind: "weekly"})
		}},
		{name: "following month day zero", check: func() (string, error) {
			return calendar.StatutoryDueDate(calendar.Period{Start: "2026-06-01", End: "2026-07-01"},
				countrypack.DueRule{Kind: countrypack.DueRuleDayOfFollowingMonth, Day: 0})
		}},
		{name: "following month day above bound", check: func() (string, error) {
			return calendar.StatutoryDueDate(calendar.Period{Start: "2026-06-01", End: "2026-07-01"},
				countrypack.DueRule{Kind: countrypack.DueRuleDayOfFollowingMonth, Day: 32})
		}},
		{name: "following month unused days", check: func() (string, error) {
			return calendar.StatutoryDueDate(calendar.Period{Start: "2026-06-01", End: "2026-07-01"},
				countrypack.DueRule{Kind: countrypack.DueRuleDayOfFollowingMonth, Day: 20, Days: 1})
		}},
		{name: "days after zero", check: func() (string, error) {
			return calendar.StatutoryDueDate(calendar.Period{Start: "2026-06-01", End: "2026-07-01"},
				countrypack.DueRule{Kind: countrypack.DueRuleDaysAfterPeriodEnd, Days: 0})
		}},
		{name: "days after above bound", check: func() (string, error) {
			return calendar.StatutoryDueDate(calendar.Period{Start: "2026-06-01", End: "2026-07-01"},
				countrypack.DueRule{Kind: countrypack.DueRuleDaysAfterPeriodEnd, Days: 367})
		}},
		{name: "days after unused day", check: func() (string, error) {
			return calendar.StatutoryDueDate(calendar.Period{Start: "2026-06-01", End: "2026-07-01"},
				countrypack.DueRule{Kind: countrypack.DueRuleDaysAfterPeriodEnd, Days: 10, Day: 1})
		}},
		{name: "months after zero", check: func() (string, error) {
			return calendar.StatutoryDueDate(calendar.Period{Start: "2026-06-01", End: "2026-07-01"},
				countrypack.DueRule{Kind: countrypack.DueRuleMonthsAfterPeriodEnd, Months: 0, Day: 1})
		}},
		{name: "months after above bound", check: func() (string, error) {
			return calendar.StatutoryDueDate(calendar.Period{Start: "2026-06-01", End: "2026-07-01"},
				countrypack.DueRule{Kind: countrypack.DueRuleMonthsAfterPeriodEnd, Months: 25, Day: 1})
		}},
		{name: "months after missing day", check: func() (string, error) {
			return calendar.StatutoryDueDate(calendar.Period{Start: "2026-06-01", End: "2026-07-01"},
				countrypack.DueRule{Kind: countrypack.DueRuleMonthsAfterPeriodEnd, Months: 6, Day: 0})
		}},
		{name: "months after unused days", check: func() (string, error) {
			return calendar.StatutoryDueDate(calendar.Period{Start: "2026-06-01", End: "2026-07-01"},
				countrypack.DueRule{Kind: countrypack.DueRuleMonthsAfterPeriodEnd, Months: 6, Day: 30, Days: 1})
		}},
		{name: "unknown opening", check: func() (string, error) {
			return calendar.OpensOn(calendar.Period{Start: "2026-06-01", End: "2026-07-01"}, "later")
		}},
		{name: "opening invalid period", check: func() (string, error) {
			return calendar.OpensOn(calendar.Period{Start: "2026-06-01", End: "2026-06-01"}, countrypack.ReturnOpenPeriodEnd)
		}},
		{name: "effective invalid date", check: func() (string, error) {
			return calendar.EffectiveDueDate("2027-02-30", testCalendar())
		}},
		{name: "effective unknown direction", check: func() (string, error) {
			cal := testCalendar()
			cal.ShiftDirection = "sometimes"
			return calendar.EffectiveDueDate("2027-02-24", cal)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := tc.check()
			if err == nil {
				t.Fatalf("got %q and nil error, want refusal", got)
			}
			if got != "" {
				t.Fatalf("refusal returned %q", got)
			}
		})
	}
}

func TestF0jComputeDueDatesPropagatesRefusals(t *testing.T) {
	t.Parallel()
	rt := countrypack.ReturnType{
		Code: "vat_monthly", TaxType: "vat", Cadences: []string{"monthly"}, Opens: "later",
		DueRule: countrypack.DueRule{Kind: countrypack.DueRuleDayOfFollowingMonth, Day: 20},
	}
	got, err := calendar.ComputeDueDates(calendar.Period{Start: "2026-06-01", End: "2026-07-01"}, rt, testCalendar())
	if err == nil {
		t.Fatal("ComputeDueDates accepted an unknown opening")
	}
	if got != (calendar.DueDates{}) {
		t.Fatalf("refusal returned %+v", got)
	}
}
