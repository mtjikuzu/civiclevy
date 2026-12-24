package calendar_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/filing/calendar"
)

func TestPeriodsMonthlyFullYearFromJuly(t *testing.T) {
	t.Parallel()
	got, err := calendar.Periods(calendar.Schedule{
		Frequency:      "monthly",
		YearEnd:        "06-30",
		EffectiveStart: "2026-07-01",
		Through:        "2027-06-30",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []calendar.Period{
		{Start: "2026-07-01", End: "2026-08-01"},
		{Start: "2026-08-01", End: "2026-09-01"},
		{Start: "2026-09-01", End: "2026-10-01"},
		{Start: "2026-10-01", End: "2026-11-01"},
		{Start: "2026-11-01", End: "2026-12-01"},
		{Start: "2026-12-01", End: "2027-01-01"},
		{Start: "2027-01-01", End: "2027-02-01"},
		{Start: "2027-02-01", End: "2027-03-01"},
		{Start: "2027-03-01", End: "2027-04-01"},
		{Start: "2027-04-01", End: "2027-05-01"},
		{Start: "2027-05-01", End: "2027-06-01"},
		{Start: "2027-06-01", End: "2027-07-01"},
	}
	if len(got) != 12 {
		t.Fatalf("period count = %d, want 12", len(got))
	}
	if got[0].Start != "2026-07-01" {
		t.Fatalf("first period starts %s, want 2026-07-01", got[0].Start)
	}
	requirePeriods(t, got, want)
}

func TestPeriodsFullYearForEveryRecurringCadence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		frequency string
		count     int
	}{
		{frequency: "monthly", count: 12},
		{frequency: "every_two_months", count: 6},
		{frequency: "quarterly", count: 4},
		{frequency: "semi_annual", count: 2},
		{frequency: "annual", count: 1},
	} {
		t.Run(tc.frequency, func(t *testing.T) {
			t.Parallel()
			got, err := calendar.Periods(calendar.Schedule{
				Frequency:      tc.frequency,
				YearEnd:        "06-30",
				EffectiveStart: "2026-07-01",
				Through:        "2027-06-30",
			})
			if err != nil {
				t.Fatal(err)
			}
			requireFullYear(t, got, tc.count)
		})
	}
}

func requireFullYear(t *testing.T, got []calendar.Period, count int) {
	t.Helper()
	if len(got) != count {
		t.Fatalf("period count = %d, want %d", len(got), count)
	}
	if got[0].Start != "2026-07-01" || got[len(got)-1].End != "2027-07-01" {
		t.Fatalf("period bounds = %v", got)
	}
	for i, period := range got {
		if period.Start >= period.End {
			t.Fatalf("period %d is empty: %v", i, period)
		}
		if i > 0 && got[i-1].End != period.Start {
			t.Fatalf("gap or overlap between %v and %v", got[i-1], period)
		}
	}
}

func TestPeriodsMonthlyEffectiveStartClipsFirstPeriod(t *testing.T) {
	t.Parallel()
	got, err := calendar.Periods(calendar.Schedule{
		Frequency:      "monthly",
		YearEnd:        "06-30",
		EffectiveStart: "2026-06-18",
		Through:        "2026-06-30",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []calendar.Period{{Start: "2026-06-18", End: "2026-07-01"}}
	requirePeriods(t, got, want)
}

func TestPeriodsClipFinalPeriodToCessationDay(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		start     string
		through   string
		cessation string
		want      []calendar.Period
	}{
		{
			name:      "mid period",
			start:     "2026-07-01",
			through:   "2026-12-31",
			cessation: "2026-09-18",
			want: []calendar.Period{
				{Start: "2026-07-01", End: "2026-08-01"},
				{Start: "2026-08-01", End: "2026-09-01"},
				{Start: "2026-09-01", End: "2026-09-19"},
			},
		},
		{
			name:      "month end",
			start:     "2026-07-01",
			through:   "2026-12-31",
			cessation: "2026-09-30",
			want: []calendar.Period{
				{Start: "2026-07-01", End: "2026-08-01"},
				{Start: "2026-08-01", End: "2026-09-01"},
				{Start: "2026-09-01", End: "2026-10-01"},
			},
		},
		{
			name:      "same as start",
			start:     "2026-06-18",
			through:   "2026-12-31",
			cessation: "2026-06-18",
			want:      []calendar.Period{{Start: "2026-06-18", End: "2026-06-19"}},
		},
		{
			name:      "cessation alone bounds the list",
			start:     "2026-07-01",
			cessation: "2026-08-15",
			want: []calendar.Period{
				{Start: "2026-07-01", End: "2026-08-01"},
				{Start: "2026-08-01", End: "2026-08-16"},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := calendar.Periods(calendar.Schedule{
				Frequency:      "monthly",
				YearEnd:        "06-30",
				EffectiveStart: tc.start,
				Through:        tc.through,
				Cessation:      tc.cessation,
			})
			if err != nil {
				t.Fatal(err)
			}
			requirePeriods(t, got, tc.want)
		})
	}
}

func TestPeriodsFebruaryYearEndQuarterlyAcrossLeapYear(t *testing.T) {
	t.Parallel()
	got, err := calendar.Periods(calendar.Schedule{
		Frequency:      "quarterly",
		YearEnd:        "02-29",
		EffectiveStart: "2027-03-01",
		Through:        "2029-02-28",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []calendar.Period{
		{Start: "2027-03-01", End: "2027-06-01"},
		{Start: "2027-06-01", End: "2027-09-01"},
		{Start: "2027-09-01", End: "2027-12-01"},
		{Start: "2027-12-01", End: "2028-03-01"},
		{Start: "2028-03-01", End: "2028-06-01"},
		{Start: "2028-06-01", End: "2028-09-01"},
		{Start: "2028-09-01", End: "2028-12-01"},
		{Start: "2028-12-01", End: "2029-03-01"},
	}
	requirePeriods(t, got, want)
	for _, period := range got {
		end, err := time.Parse(time.DateOnly, period.End)
		if err != nil {
			t.Fatal(err)
		}
		if end.Day() != 1 {
			t.Fatalf("boundary %s is not a month end", period.End)
		}
	}
	if got[3].Start != "2027-12-01" || got[3].End != "2028-03-01" {
		t.Fatalf("leap quarter = %v, want it to contain 2028-02-29", got[3])
	}
}

func TestPeriodsNonRecurringYieldNoPeriods(t *testing.T) {
	t.Parallel()
	for _, frequency := range []string{"occasional", "non_regular"} {
		t.Run(frequency, func(t *testing.T) {
			t.Parallel()
			bounds, err := calendar.Bounds("2026-07-01", frequency, "06-30")
			if err != nil {
				t.Fatal(err)
			}
			if bounds != (calendar.Period{}) {
				t.Fatalf("bounds = %v, want zero period", bounds)
			}
			periods, err := calendar.Periods(calendar.Schedule{
				Frequency:      frequency,
				YearEnd:        "06-30",
				EffectiveStart: "2026-07-01",
				Through:        "2027-06-30",
			})
			if err != nil {
				t.Fatal(err)
			}
			if len(periods) != 0 {
				t.Fatalf("periods = %v, want none", periods)
			}
		})
	}
}

func TestPeriodsRefusesInvalidInput(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		check func() ([]calendar.Period, error)
	}{
		{
			name: "unknown cadence",
			check: func() ([]calendar.Period, error) {
				period, err := calendar.Bounds("2026-07-01", "weekly", "06-30")
				return []calendar.Period{period}, err
			},
		},
		{
			name: "invalid day",
			check: func() ([]calendar.Period, error) {
				period, err := calendar.Bounds("2026-02-30", "monthly", "06-30")
				return []calendar.Period{period}, err
			},
		},
		{
			name: "non-canonical day",
			check: func() ([]calendar.Period, error) {
				period, err := calendar.Bounds("2026-7-1", "monthly", "06-30")
				return []calendar.Period{period}, err
			},
		},
		{
			name: "invalid year end month",
			check: func() ([]calendar.Period, error) {
				period, err := calendar.Bounds("2026-07-01", "monthly", "13-01")
				return []calendar.Period{period}, err
			},
		},
		{
			name: "invalid year end day",
			check: func() ([]calendar.Period, error) {
				period, err := calendar.Bounds("2026-07-01", "monthly", "02-30")
				return []calendar.Period{period}, err
			},
		},
		{
			name: "short year end",
			check: func() ([]calendar.Period, error) {
				period, err := calendar.Bounds("2026-07-01", "monthly", "6-30")
				return []calendar.Period{period}, err
			},
		},
		{
			name: "periods unknown cadence",
			check: func() ([]calendar.Period, error) {
				return calendar.Periods(calendar.Schedule{
					Frequency:      "weekly",
					YearEnd:        "06-30",
					EffectiveStart: "2026-07-01",
					Through:        "2026-12-31",
				})
			},
		},
		{
			name: "periods invalid year end",
			check: func() ([]calendar.Period, error) {
				return calendar.Periods(calendar.Schedule{
					Frequency:      "monthly",
					YearEnd:        "02-30",
					EffectiveStart: "2026-07-01",
					Through:        "2026-12-31",
				})
			},
		},
		{
			name: "missing list bound",
			check: func() ([]calendar.Period, error) {
				return calendar.Periods(calendar.Schedule{
					Frequency:      "monthly",
					YearEnd:        "06-30",
					EffectiveStart: "2026-07-01",
				})
			},
		},
		{
			name: "invalid effective start",
			check: func() ([]calendar.Period, error) {
				return calendar.Periods(calendar.Schedule{
					Frequency:      "monthly",
					YearEnd:        "06-30",
					EffectiveStart: "2026-02-30",
					Through:        "2026-12-31",
				})
			},
		},
		{
			name: "invalid through",
			check: func() ([]calendar.Period, error) {
				return calendar.Periods(calendar.Schedule{
					Frequency:      "monthly",
					YearEnd:        "06-30",
					EffectiveStart: "2026-07-01",
					Through:        "2026-13-01",
				})
			},
		},
		{
			name: "invalid cessation",
			check: func() ([]calendar.Period, error) {
				return calendar.Periods(calendar.Schedule{
					Frequency:      "monthly",
					YearEnd:        "06-30",
					EffectiveStart: "2026-07-01",
					Cessation:      "2026-09-31",
				})
			},
		},
		{
			name: "cessation before start",
			check: func() ([]calendar.Period, error) {
				return calendar.Periods(calendar.Schedule{
					Frequency:      "monthly",
					YearEnd:        "06-30",
					EffectiveStart: "2026-07-01",
					Cessation:      "2026-06-30",
				})
			},
		},
		{
			name: "through before start",
			check: func() ([]calendar.Period, error) {
				return calendar.Periods(calendar.Schedule{
					Frequency:      "monthly",
					YearEnd:        "06-30",
					EffectiveStart: "2026-07-01",
					Through:        "2026-06-30",
				})
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := tc.check()
			if err == nil {
				t.Fatalf("got %v and nil error, want refusal", got)
			}
			for _, period := range got {
				if period != (calendar.Period{}) {
					t.Fatalf("refusal returned period %v", period)
				}
			}
		})
	}
}

func TestBoundsAndPeriodsAgreeWithRegistryOracle(t *testing.T) {
	t.Parallel()
	frequencies := []string{"monthly", "every_two_months", "quarterly", "semi_annual", "annual", "occasional", "non_regular"}
	yearEnds := []string{"06-30", "12-31", "03-15", "02-29", "02-28", "04-30", "11-30"}
	days := []string{"2024-02-29", "2026-06-15", "2026-06-18", "2026-07-01", "2027-01-01", "2027-03-01", "2027-12-31", "2028-02-29", "2028-03-01", "2029-06-30"}
	for _, frequency := range frequencies {
		for _, yearEnd := range yearEnds {
			for _, day := range days {
				checkOracleCase(t, frequency, yearEnd, day)
			}
		}
	}
}

func checkOracleCase(t *testing.T, frequency, yearEnd, day string) {
	t.Helper()
	oracleStart, oracleEnd, err := oracleFilingPeriodBounds(day, frequency, yearEnd)
	if err != nil {
		t.Fatalf("%s %s %s oracle: %v", frequency, yearEnd, day, err)
	}
	got, err := calendar.Bounds(day, frequency, yearEnd)
	if err != nil {
		t.Fatalf("%s %s %s Bounds: %v", frequency, yearEnd, day, err)
	}
	if oracleEnd == "" {
		if got != (calendar.Period{}) {
			t.Fatalf("%s %s %s Bounds = %v, want zero period", frequency, yearEnd, day, got)
		}
		periods, err := calendar.Periods(calendar.Schedule{
			Frequency: frequency, YearEnd: yearEnd, EffectiveStart: day, Through: day,
		})
		if err != nil || len(periods) != 0 {
			t.Fatalf("%s %s %s periods = %v, %v", frequency, yearEnd, day, periods, err)
		}
		return
	}
	if got.Start != oracleStart || got.End != oracleEnd {
		t.Fatalf("%s %s %s Bounds = %v, oracle = %s..%s", frequency, yearEnd, day, got, oracleStart, oracleEnd)
	}
	fiscal, err := oracleTransitionalPeriod(yearEnd, yearEnd, day)
	if err != nil {
		t.Fatalf("%s %s %s transitional: %v", frequency, yearEnd, day, err)
	}
	periods, err := calendar.Periods(calendar.Schedule{
		Frequency: frequency, YearEnd: yearEnd, EffectiveStart: fiscal.Start, Through: fiscal.End,
	})
	if err != nil {
		t.Fatalf("%s %s %s Periods: %v", frequency, yearEnd, day, err)
	}
	var want []calendar.Period
	cursor := fiscal.Start
	for cursor <= fiscal.End {
		start, end, err := oracleFilingPeriodBounds(cursor, frequency, yearEnd)
		if err != nil {
			t.Fatalf("%s %s %s walk %d: %v", frequency, yearEnd, day, len(want), err)
		}
		want = append(want, calendar.Period{Start: max(start, fiscal.Start), End: end})
		cursor = end
	}
	requirePeriods(t, periods, want)
}

func requirePeriods(t *testing.T, got, want []calendar.Period) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("periods = %v, want %v", got, want)
	}
}

type oraclePeriod struct {
	Start  string
	End    string
	Months int
}

func oracleFilingPeriodBounds(day, frequency, yearEnd string) (string, string, error) {
	months := map[string]int{
		"monthly": 1, "every_two_months": 2, "quarterly": 3,
		"semi_annual": 6, "annual": 12, "occasional": 0, "non_regular": 0,
	}[frequency]
	if months == 0 {
		if frequency != "occasional" && frequency != "non_regular" {
			return "", "", fmt.Errorf("unknown filing cadence %q", frequency)
		}
		return "", "", nil
	}
	if months == 1 {
		parsed, err := time.Parse(time.DateOnly, day)
		if err != nil {
			return "", "", err
		}
		start := time.Date(parsed.Year(), parsed.Month(), 1, 0, 0, 0, 0, time.UTC)
		return start.Format(time.DateOnly), start.AddDate(0, 1, 0).Format(time.DateOnly), nil
	}
	year, err := oracleTransitionalPeriod(yearEnd, yearEnd, day)
	if err != nil {
		return "", "", err
	}
	end, err := time.Parse(time.DateOnly, year.End)
	if err != nil {
		return "", "", err
	}
	start := year.Start
	for offset := months - int(time.December); offset <= 0; offset += months {
		boundary := oracleFiscalBoundary(end, offset).Format(time.DateOnly)
		if day < boundary {
			return start, boundary, nil
		}
		start = boundary
	}
	return "", "", fmt.Errorf("date outside filing year: %s", day)
}

func oracleTransitionalPeriod(previous, next, effective string) (oraclePeriod, error) {
	day, err := time.Parse(time.DateOnly, effective)
	if err != nil {
		return oraclePeriod{}, err
	}
	oldYear, newYear := day.Year(), day.Year()
	monthDay := day.Format("01-02")
	if previous >= monthDay {
		oldYear--
	}
	if next < monthDay {
		newYear++
	}
	oldEnd, err := oracleYearEndIn(oldYear, previous)
	if err != nil {
		return oraclePeriod{}, err
	}
	newEnd, err := oracleYearEndIn(newYear, next)
	if err != nil {
		return oraclePeriod{}, err
	}
	months := (newEnd.Year()-oldEnd.Year())*int(time.December) + int(newEnd.Month()-oldEnd.Month())
	return oraclePeriod{
		Start:  oldEnd.AddDate(0, 0, 1).Format(time.DateOnly),
		End:    newEnd.Format(time.DateOnly),
		Months: max(1, months),
	}, nil
}

func oracleYearEndIn(year int, monthDay string) (time.Time, error) {
	if monthDay == "02-29" {
		return time.Date(year, time.March, 0, 0, 0, 0, 0, time.UTC), nil
	}
	return time.Parse(time.DateOnly, fmt.Sprintf("%04d-%s", year, monthDay))
}

func oracleFiscalBoundary(end time.Time, offset int) time.Time {
	last := time.Date(end.Year(), end.Month()+time.Month(offset)+1, 0, 0, 0, 0, 0, time.UTC)
	if end.AddDate(0, 0, 1).Day() == 1 || end.Day() >= last.Day() {
		return last.AddDate(0, 0, 1)
	}
	return time.Date(last.Year(), last.Month(), end.Day()+1, 0, 0, 0, 0, time.UTC)
}
