package countrypack

import (
	"testing"
	"time"
)

func date2026(month time.Month, day, hour, minute, second, nanosecond int) time.Time {
	return time.Date(2026, month, day, hour, minute, second, nanosecond, time.UTC)
}

type boundsCase struct {
	name  string
	zone  string
	day   string
	first time.Time
	last  time.Time
}

type dayInstantCase struct {
	name    string
	zone    string
	instant time.Time
	want    string
}

func assertBounds(t *testing.T, tc boundsCase) (time.Time, time.Time) {
	t.Helper()
	first, last, err := (&Pack{Timezone: tc.zone}).LocalDayBounds(tc.day)
	if err != nil {
		t.Fatalf("LocalDayBounds() error = %v", err)
	}
	if !first.Equal(tc.first) || !last.Equal(tc.last) {
		t.Fatalf("LocalDayBounds() = [%s, %s], want [%s, %s]",
			first.Format(time.RFC3339Nano), last.Format(time.RFC3339Nano),
			tc.first.Format(time.RFC3339Nano), tc.last.Format(time.RFC3339Nano))
	}
	return first, last
}

func assertLocalDay(t *testing.T, zone string, instant time.Time, want string) {
	t.Helper()
	got, err := (&Pack{Timezone: zone}).LocalDay(instant)
	if err != nil {
		t.Fatalf("LocalDay(%s) error = %v", instant.Format(time.RFC3339Nano), err)
	}
	if got != want {
		t.Fatalf("LocalDay(%s) = %q, want %q", instant.Format(time.RFC3339Nano), got, want)
	}
}

// TestF0kLocalDayResolvesFromPackZone proves an instant becomes the statutory
// local day in the pack's zone, including across local midnight.
func TestF0kLocalDayResolvesFromPackZone(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	cases := []dayInstantCase{
		{name: "utc", zone: "UTC", instant: date2026(time.July, 20, 22, 30, 0, 0), want: "2026-07-20"},
		{name: "two hours ahead", zone: "Etc/GMT-2", instant: date2026(time.July, 20, 22, 30, 0, 0), want: "2026-07-21"},
		{name: "five hours behind", zone: "Etc/GMT+5", instant: date2026(time.July, 21, 4, 30, 0, 0), want: "2026-07-20"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertLocalDay(t, tc.zone, tc.instant, tc.want)
		})
	}
}

// TestF0kLocalDayBoundsRoundTrip proves the reverse helper returns the first
// and last instant of a local day and both resolve back to that day.
func TestF0kLocalDayBoundsRoundTrip(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	cases := []boundsCase{
		{
			name:  "utc",
			zone:  "UTC",
			day:   "2026-07-20",
			first: date2026(time.July, 20, 0, 0, 0, 0),
			last:  date2026(time.July, 20, 23, 59, 59, 999999999),
		},
		{
			name:  "two hours ahead",
			zone:  "Etc/GMT-2",
			day:   "2026-07-21",
			first: date2026(time.July, 20, 22, 0, 0, 0),
			last:  date2026(time.July, 21, 21, 59, 59, 999999999),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			first, last := assertBounds(t, tc)
			assertLocalDay(t, tc.zone, first, tc.day)
			assertLocalDay(t, tc.zone, last, tc.day)
		})
	}
}

// TestF0kLocalDayBoundsAcrossDST proves daylight-saving transitions shorten
// and lengthen a local day without skipping or repeating the date, including
// a zone whose transition falls at midnight.
func TestF0kLocalDayBoundsAcrossDST(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	cases := []boundsCase{
		{
			name:  "london spring forward",
			zone:  "Europe/London",
			day:   "2026-03-29",
			first: date2026(time.March, 29, 0, 0, 0, 0),
			last:  date2026(time.March, 29, 22, 59, 59, 999999999),
		},
		{
			name:  "london fall back",
			zone:  "Europe/London",
			day:   "2026-10-25",
			first: date2026(time.October, 24, 23, 0, 0, 0),
			last:  date2026(time.October, 25, 23, 59, 59, 999999999),
		},
		{
			name:  "santiago spring forward at midnight",
			zone:  "America/Santiago",
			day:   "2026-09-06",
			first: date2026(time.September, 6, 4, 0, 0, 0),
			last:  date2026(time.September, 7, 2, 59, 59, 999999999),
		},
		{
			name:  "santiago fall back at midnight",
			zone:  "America/Santiago",
			day:   "2026-04-04",
			first: date2026(time.April, 4, 3, 0, 0, 0),
			last:  date2026(time.April, 5, 3, 59, 59, 999999999),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertBounds(t, tc)
		})
	}
}

// TestF0kLocalDayAcrossDSTInstants proves instants on either side of a
// daylight-saving change resolve to the correct local day.
func TestF0kLocalDayAcrossDSTInstants(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	cases := []dayInstantCase{
		{name: "london before spring", zone: "Europe/London", instant: date2026(time.March, 28, 23, 59, 59, 0), want: "2026-03-28"},
		{name: "london spring first minute", zone: "Europe/London", instant: date2026(time.March, 29, 0, 0, 0, 0), want: "2026-03-29"},
		{name: "london before clock jump", zone: "Europe/London", instant: date2026(time.March, 29, 0, 59, 59, 0), want: "2026-03-29"},
		{name: "london after clock jump", zone: "Europe/London", instant: date2026(time.March, 29, 1, 0, 0, 0), want: "2026-03-29"},
		{name: "london end of short day", zone: "Europe/London", instant: date2026(time.March, 29, 22, 59, 59, 0), want: "2026-03-29"},
		{name: "london next local midnight", zone: "Europe/London", instant: date2026(time.March, 29, 23, 0, 0, 0), want: "2026-03-30"},
		{name: "london before fall back", zone: "Europe/London", instant: date2026(time.October, 25, 0, 59, 59, 0), want: "2026-10-25"},
		{name: "london after fall back", zone: "Europe/London", instant: date2026(time.October, 25, 1, 0, 0, 0), want: "2026-10-25"},
		{name: "london end of long day", zone: "Europe/London", instant: date2026(time.October, 25, 23, 59, 59, 0), want: "2026-10-25"},
		{name: "london next day after long day", zone: "Europe/London", instant: date2026(time.October, 26, 0, 0, 0, 0), want: "2026-10-26"},
		{name: "santiago before skipped midnight", zone: "America/Santiago", instant: date2026(time.September, 6, 3, 59, 59, 0), want: "2026-09-05"},
		{name: "santiago after skipped midnight", zone: "America/Santiago", instant: date2026(time.September, 6, 4, 0, 0, 0), want: "2026-09-06"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertLocalDay(t, tc.zone, tc.instant, tc.want)
		})
	}
}

// TestF0kLocalDayBoundsCoverYearWithoutGapOrRepeat proves consecutive local
// days join exactly in zones with and without daylight saving.
func TestF0kLocalDayBoundsCoverYearWithoutGapOrRepeat(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	for _, zone := range []string{"UTC", "Europe/London", "America/Santiago"} {
		t.Run(zone, func(t *testing.T) {
			t.Parallel()
			assertConsecutiveLocalDays(t, zone)
		})
	}
}

func assertConsecutiveLocalDays(t *testing.T, zone string) {
	t.Helper()
	pack := &Pack{Timezone: zone}
	start := date2026(time.January, 1, 0, 0, 0, 0)
	end := start.AddDate(1, 0, 0)
	var previousLast time.Time
	days := 0
	for date := start; date.Before(end); date = date.AddDate(0, 0, 1) {
		previousLast = assertLocalDayInSequence(t, pack, date, previousLast)
		days++
	}
	if days != 365 {
		t.Fatalf("covered %d days, want 365", days)
	}
}

func assertLocalDayInSequence(t *testing.T, pack *Pack, date, previousLast time.Time) time.Time {
	t.Helper()
	day := date.Format(time.DateOnly)
	nextDay := date.AddDate(0, 0, 1).Format(time.DateOnly)
	first, last, err := pack.LocalDayBounds(day)
	if err != nil {
		t.Fatalf("LocalDayBounds(%s) error = %v", day, err)
	}
	assertLocalDay(t, pack.Timezone, first, day)
	assertLocalDay(t, pack.Timezone, last, day)
	assertLocalDay(t, pack.Timezone, last.Add(time.Nanosecond), nextDay)
	if !previousLast.IsZero() && !first.Equal(previousLast.Add(time.Nanosecond)) {
		t.Fatalf("gap before %s: previous last %s, next first %s",
			day, previousLast.Format(time.RFC3339Nano), first.Format(time.RFC3339Nano))
	}
	return last
}

// TestF0kLocalDayRefusesInvalidInput proves invalid zones and days return
// errors rather than a guessed day.
func TestF0kLocalDayRefusesInvalidInput(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	instant := date2026(time.July, 20, 22, 30, 0, 0)
	if _, err := (&Pack{Timezone: "Not/AZone"}).LocalDay(instant); err == nil {
		t.Fatal("LocalDay() with unknown zone = nil, want error")
	}
	if _, err := (&Pack{}).LocalDay(instant); err == nil {
		t.Fatal("LocalDay() with missing zone = nil, want error")
	}
	var nilPack *Pack
	if _, err := nilPack.LocalDay(instant); err == nil {
		t.Fatal("LocalDay() on nil pack = nil, want error")
	}
	pack := &Pack{Timezone: "UTC"}
	if _, _, err := pack.LocalDayBounds("2026-02-30"); err == nil {
		t.Fatal("LocalDayBounds() with invalid day = nil, want error")
	}
	if _, _, err := (&Pack{Timezone: "Not/AZone"}).LocalDayBounds("2026-07-20"); err == nil {
		t.Fatal("LocalDayBounds() with unknown zone = nil, want error")
	}
	if _, _, err := (&Pack{Timezone: "Pacific/Apia"}).LocalDayBounds("2011-12-30"); err == nil {
		t.Fatal("LocalDayBounds() with a skipped local day = nil, want error")
	}
}

// TestF0qStartupAcceptsAnyIANAZone proves the shipped pack remains on UTC and
// loading valid non-UTC IANA zones succeeds, while invalid zones still fail.
func TestF0qStartupAcceptsAnyIANAZone(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	for _, zone := range []string{"Etc/GMT-2", "Europe/London", "America/Santiago"} {
		pack, err := loadMutated(t, func(m map[string]any) {
			set(m, "timezone", zone)
		})
		if err != nil {
			t.Fatalf("Load timezone %q error = %v, want nil", zone, err)
		}
		if pack.Timezone != zone {
			t.Fatalf("loaded timezone = %q, want %q", pack.Timezone, zone)
		}
		day, err := pack.LocalDay(date2026(time.July, 20, 22, 30, 0, 0))
		if err != nil {
			t.Fatalf("LocalDay() for %q error = %v", zone, err)
		}
		if day == "" {
			t.Fatalf("LocalDay() for %q returned no day", zone)
		}
	}
	for _, zone := range []string{"Not/AZone", "", "UTC "} {
		_, err := loadMutated(t, func(m map[string]any) {
			set(m, "timezone", zone)
		})
		assertNamedFailure(t, err, "timezone", zone)
	}
	pack, err := Load(validPackBytes(t), testClock())
	if err != nil {
		t.Fatalf("Load valid pack = %v, want nil", err)
	}
	if pack.Timezone != "UTC" {
		t.Fatalf("shipped pack timezone = %q, want UTC", pack.Timezone)
	}
	day, err := pack.LocalDay(date2026(time.July, 20, 22, 30, 0, 0))
	if err != nil {
		t.Fatalf("LocalDay() error = %v", err)
	}
	if day != "2026-07-20" {
		t.Fatalf("LocalDay() on shipped pack = %q, want 2026-07-20", day)
	}
}

// TestF0qJ3DeadlineSecondResolvesByLocalDay proves the statutory local day
// flips at local midnight in a two-hour-ahead zone, so a filing one second
// after local midnight is a day late even though the UTC date is unchanged.
func TestF0qJ3DeadlineSecondResolvesByLocalDay(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	pack := &Pack{Timezone: "Etc/GMT-2"}
	const dueDate = "2027-01-20"
	cases := []struct {
		name    string
		instant time.Time
		day     string
		late    int
	}{
		{name: "on time", instant: date2027(time.January, 20, 21, 59, 58, 0), day: "2027-01-20", late: 0},
		{name: "one day late", instant: date2027(time.January, 20, 22, 0, 1, 0), day: "2027-01-21", late: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			day, err := pack.LocalDay(tc.instant)
			if err != nil {
				t.Fatalf("LocalDay() error = %v", err)
			}
			if day != tc.day {
				t.Fatalf("LocalDay() = %q, want %q", day, tc.day)
			}
			late, err := localDayDifference(dueDate, day)
			if err != nil {
				t.Fatalf("day difference error = %v", err)
			}
			if late != tc.late {
				t.Fatalf("late days = %d, want %d", late, tc.late)
			}
		})
	}
}

func date2027(month time.Month, day, hour, minute, second, nanosecond int) time.Time {
	return time.Date(2027, month, day, hour, minute, second, nanosecond, time.UTC)
}

func localDayDifference(from, to string) (int, error) {
	start, err := time.Parse(time.DateOnly, from)
	if err != nil {
		return 0, err
	}
	end, err := time.Parse(time.DateOnly, to)
	if err != nil {
		return 0, err
	}
	return int(end.Sub(start) / (24 * time.Hour)), nil
}

func TestF0qStatutoryDayHelperHandlesMissingAndInvalidZones(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	instant := date2027(time.January, 20, 22, 0, 1, 0)
	if got := StatutoryDay(nil, instant); got != "2027-01-20" {
		t.Fatalf("StatutoryDay(nil) = %q, want 2027-01-20", got)
	}
	if got := StatutoryDay(&Pack{}, instant); got != "2027-01-20" {
		t.Fatalf("StatutoryDay(empty) = %q, want 2027-01-20", got)
	}
	if got := StatutoryDayPlus(&Pack{Timezone: "Etc/GMT-2"}, instant, 1); got != "2027-01-22" {
		t.Fatalf("StatutoryDayPlus = %q, want 2027-01-22", got)
	}
	defer func() {
		if recover() == nil {
			t.Fatal("StatutoryDay with invalid timezone did not panic")
		}
	}()
	_ = StatutoryDay(&Pack{Timezone: "Not/AZone"}, instant)
}
