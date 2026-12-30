package delay

import (
	"slices"
	"testing"
	"time"
)

func date(year int, month time.Month, dayOfMonth int) time.Time {
	return time.Date(year, month, dayOfMonth, 0, 0, 0, 0, time.UTC)
}

func instant(dayOfMonth, hour int) time.Time {
	return time.Date(2026, time.January, dayOfMonth, hour, 0, 0, 0, time.UTC)
}

func closedPause(opened, closed time.Time) Pause {
	return Pause{Reason: "information_request", OpenedAt: opened, ClosedAt: &closed}
}

func TestComputeExampleAndCalendarDueDay(t *testing.T) {
	t.Parallel()
	closed := instant(15, 9)
	got := Compute(Input{
		AcceptedAt: instant(1, 12),
		AsOf:       instant(20, 15),
		LimitDays:  30,
		Pauses:     []Pause{{Reason: "information_request", OpenedAt: instant(5, 8), ClosedAt: &closed}},
	})
	if got.ElapsedDays != 20 || got.PausedDays != 11 || got.NetAge != 9 || !got.DueDay.Equal(date(2026, time.February, 10)) {
		t.Fatalf("summary = %+v, want elapsed 20 paused 11 net 9 due 2026-02-10", got)
	}
}

func TestComputeCases(t *testing.T) {
	t.Parallel()
	closed := instant(15, 0)
	accepted := date(2026, time.January, 1)
	tests := []struct {
		name        string
		asOf        time.Time
		limit       int
		pauses      []Pause
		wantElapsed int
		wantPaused  int
		wantNet     int
		wantDue     time.Time
	}{
		{"inclusive acceptance day", accepted, 30, nil, 1, 0, 1, date(2026, time.January, 30)},
		{"open pause reaches evaluation day", date(2026, time.January, 10), 30,
			[]Pause{{Reason: "verification", OpenedAt: instant(5, 23)}}, 10, 6, 4, date(2026, time.February, 5)},
		{"closed pause past evaluation clamps", date(2026, time.January, 10), 30,
			[]Pause{closedPause(date(2026, time.January, 5), closed)}, 10, 6, 4, date(2026, time.February, 5)},
		{"overlapping pauses count once", date(2026, time.January, 20), 30,
			[]Pause{closedPause(date(2026, time.January, 5), date(2026, time.January, 12)),
				closedPause(date(2026, time.January, 10), date(2026, time.January, 15))}, 20, 11, 9, date(2026, time.February, 10)},
		{"pause before acceptance clamps", date(2026, time.January, 5), 30,
			[]Pause{closedPause(date(2025, time.December, 20), date(2026, time.January, 2))}, 5, 2, 3, date(2026, time.February, 1)},
		{"pause after evaluation ignored", date(2026, time.January, 5), 30,
			[]Pause{closedPause(date(2026, time.February, 1), date(2026, time.February, 3))}, 5, 0, 5, date(2026, time.January, 30)},
		{"reversed pause ignored", date(2026, time.January, 5), 30,
			[]Pause{closedPause(date(2026, time.January, 4), date(2026, time.January, 2))}, 5, 0, 5, date(2026, time.January, 30)},
		{"pause after due does not move past due", date(2026, time.January, 31), 10,
			[]Pause{closedPause(date(2026, time.January, 12), date(2026, time.January, 15))}, 31, 4, 27, date(2026, time.January, 10)},
		{"evaluation before acceptance", date(2025, time.December, 31), 5, nil, 0, 0, 0, date(2026, time.January, 5)},
		{"invalid limit owns zero due day", accepted, 0, nil, 1, 0, 1, time.Time{}},
		{"net clamps to zero when pauses cover elapsed", accepted, 5,
			[]Pause{{Reason: "verification", OpenedAt: date(2025, time.December, 1)}}, 1, 1, 0, date(2026, time.January, 6)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := Compute(Input{AcceptedAt: accepted, AsOf: tc.asOf, LimitDays: tc.limit, Pauses: tc.pauses})
			if got.ElapsedDays != tc.wantElapsed || got.PausedDays != tc.wantPaused ||
				got.NetAge != tc.wantNet || !got.DueDay.Equal(tc.wantDue) {
				t.Fatalf("summary = %+v, want elapsed %d paused %d net %d due %v",
					got, tc.wantElapsed, tc.wantPaused, tc.wantNet, tc.wantDue)
			}
		})
	}
}

func workingCount(start, end time.Time) int {
	from := day(start)
	to := day(end)
	if to.Before(from) {
		return 0
	}
	count := 0
	for cursor := from; !cursor.After(to); cursor = cursor.AddDate(0, 0, 1) {
		if cursor.Weekday() != time.Saturday && cursor.Weekday() != time.Sunday {
			count++
		}
	}
	return count
}

func TestComputeWorkingDays(t *testing.T) {
	t.Parallel()
	friday := date(2026, time.January, 2)
	closed := date(2026, time.January, 7)
	tests := []struct {
		name        string
		accepted    time.Time
		asOf        time.Time
		pauses      []Pause
		wantElapsed int
		wantPaused  int
		wantNet     int
		wantDue     time.Time
	}{
		{"weekend excluded from elapsed", friday, date(2026, time.January, 6), nil, 3, 0, 3, date(2026, time.January, 6)},
		{"weekend excluded from pause", friday, date(2026, time.January, 12), []Pause{closedPause(date(2026, time.January, 5), closed)}, 7, 3, 4, date(2026, time.January, 9)},
		{"accepted on weekend starts next business day", date(2026, time.January, 3), date(2026, time.January, 5), nil, 1, 0, 1, date(2026, time.January, 7)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := Compute(Input{AcceptedAt: tc.accepted, AsOf: tc.asOf, LimitDays: 3, Pauses: tc.pauses, Count: workingCount})
			if got.ElapsedDays != tc.wantElapsed || got.PausedDays != tc.wantPaused ||
				got.NetAge != tc.wantNet || !got.DueDay.Equal(tc.wantDue) {
				t.Fatalf("summary = %+v, want elapsed %d paused %d net %d due %v",
					got, tc.wantElapsed, tc.wantPaused, tc.wantNet, tc.wantDue)
			}
		})
	}
}

func TestComputeLateIntervals(t *testing.T) {
	t.Parallel()
	accepted := date(2026, time.March, 1)
	first := closedPause(date(2026, time.March, 5), date(2026, time.March, 15))
	second := closedPause(date(2026, time.April, 13), date(2026, time.April, 14))
	tests := []struct {
		name    string
		asOf    time.Time
		pauses  []Pause
		limit   int
		count   func(time.Time, time.Time) int
		want    []Interval
		wantDue time.Time
	}{
		{"five late days", date(2026, time.April, 15), []Pause{first}, 30, nil,
			[]Interval{{date(2026, time.April, 11), date(2026, time.April, 15)}}, date(2026, time.April, 10)},
		{"second pause splits runs", date(2026, time.April, 17), []Pause{first, second}, 30, nil,
			[]Interval{
				{date(2026, time.April, 11), date(2026, time.April, 12)},
				{date(2026, time.April, 15), date(2026, time.April, 17)},
			}, date(2026, time.April, 10)},
		{"below limit", date(2026, time.March, 25), nil, 30, nil, nil, date(2026, time.March, 30)},
		{"due day only", date(2026, time.April, 10), []Pause{first}, 30, nil, nil, date(2026, time.April, 10)},
		{"working days split at weekend", date(2026, time.January, 19), nil, 5, workingCount,
			[]Interval{
				{date(2026, time.January, 12), date(2026, time.January, 16)},
				{date(2026, time.January, 19), date(2026, time.January, 19)},
			}, date(2026, time.January, 9)},
		{"invalid limit has no late days", date(2026, time.March, 25), nil, 0, nil, nil, time.Time{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			acceptedAt := accepted
			if tc.count != nil {
				acceptedAt = date(2026, time.January, 5)
			}
			got := Compute(Input{AcceptedAt: acceptedAt, AsOf: tc.asOf, LimitDays: tc.limit,
				Pauses: tc.pauses, Count: tc.count})
			if !slices.Equal(got.Late, tc.want) || !got.DueDay.Equal(tc.wantDue) {
				t.Fatalf("late = %v, due = %v; want %v, %v", got.Late, got.DueDay, tc.want, tc.wantDue)
			}
		})
	}
}

func TestComputeNetAgeIsBoundedForAnyPauseSet(t *testing.T) {
	t.Parallel()
	for _, in := range boundedClockInputs() {
		got := Compute(in)
		if got.NetAge < 0 || got.NetAge > got.ElapsedDays || got.PausedDays < 0 {
			t.Fatalf("accepted %v as of %v: summary %+v outside bounds", in.AcceptedAt, in.AsOf, got)
		}
		if !got.DueDay.Equal(day(got.DueDay)) || (in.Count != nil && !countedDay(got.DueDay)) {
			t.Fatalf("accepted %v as of %v: due day %v is not a counted day", in.AcceptedAt, in.AsOf, got.DueDay)
		}
	}
}

func boundedClockInputs() []Input {
	accepted := date(2026, time.March, 1)
	inputs := make([]Input, 0, 70*12*2)
	for days := range 70 {
		asOf := accepted.AddDate(0, 0, days)
		for offset := range 12 {
			pauses := generatedPauses(accepted, offset)
			for _, count := range []func(time.Time, time.Time) int{nil, workingCount} {
				inputs = append(inputs, Input{
					AcceptedAt: accepted, AsOf: asOf, LimitDays: 30,
					Pauses: pauses, Count: count,
				})
			}
		}
	}
	return inputs
}

func TestClampBounds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ value, low, high, want int }{
		{-1, 0, 5, 0},
		{3, 0, 5, 3},
		{9, 0, 5, 5},
	} {
		if got := clamp(tc.value, tc.low, tc.high); got != tc.want {
			t.Fatalf("clamp(%d, %d, %d) = %d, want %d", tc.value, tc.low, tc.high, got, tc.want)
		}
	}
}

func generatedPauses(accepted time.Time, offset int) []Pause {
	base := accepted.AddDate(0, 0, offset-5)
	closeOne := base.AddDate(0, 0, offset%7+2)
	open := base.AddDate(0, 0, 4)
	closer := base.AddDate(0, 0, 2)
	return []Pause{
		closedPause(base, closeOne),
		closedPause(open, open.AddDate(0, 0, 3)),
		{Reason: "verification", OpenedAt: base.AddDate(0, 0, 1)},
		closedPause(closer, base),
		closedPause(base.AddDate(0, 0, 90), base.AddDate(0, 0, 100)),
	}
}

func countedDay(at time.Time) bool {
	return at.Equal(day(at)) && at.Weekday() != time.Saturday && at.Weekday() != time.Sunday
}

func TestPauseSpansAreMergedInOrder(t *testing.T) {
	t.Parallel()
	spans := mergeSpans([]span{
		{start: date(2026, time.January, 10), end: date(2026, time.January, 12)},
		{start: date(2026, time.January, 5), end: date(2026, time.January, 8)},
		{start: date(2026, time.January, 8), end: date(2026, time.January, 9)},
	})
	want := []span{
		{start: date(2026, time.January, 5), end: date(2026, time.January, 12)},
	}
	if !slices.Equal(spans, want) {
		t.Fatalf("merged = %v, want %v", spans, want)
	}
	if got := calendarDays(date(2026, time.January, 5), date(2026, time.January, 4)); got != 0 {
		t.Fatalf("reversed calendar days = %d", got)
	}
}
