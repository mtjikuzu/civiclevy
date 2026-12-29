// Package delay computes a refund claim's elapsed days, paused days, net age
// and due day. It is pure: callers supply the acceptance instant, the
// evaluation instant, the limit, the pauses and the day counter.
package delay

import (
	"slices"
	"time"
)

// Pause is one recorded pause with its reason, opening instant and optional
// closing instant. A nil closing instant leaves the pause open at the
// evaluation instant.
type Pause struct {
	Reason   string
	OpenedAt time.Time
	ClosedAt *time.Time
}

// Input is one clock evaluation. Count returns the number of counted days in
// the inclusive date range start to end. A nil Count counts calendar days.
type Input struct {
	AcceptedAt time.Time
	AsOf       time.Time
	LimitDays  int
	Pauses     []Pause
	Count      func(start, end time.Time) int
}

// Summary is the resulting age and due day. DueDay is a UTC date at midnight.
type Summary struct {
	ElapsedDays int
	PausedDays  int
	NetAge      int
	DueDay      time.Time
}

type span struct {
	start time.Time
	end   time.Time
}

// Compute evaluates the refund clock at Input.AsOf. Pause time is clamped to
// the accepted-to-evaluated range and overlapping pauses count once. Net age
// is always between zero and the elapsed days.
func Compute(in Input) Summary {
	count := in.Count
	if count == nil {
		count = calendarDays
	}
	accepted := day(in.AcceptedAt)
	asOf := day(in.AsOf)
	if asOf.Before(accepted) {
		return Summary{DueDay: dueDay(accepted, in.LimitDays, nil, count)}
	}
	spans := mergeSpans(clampPauses(in.Pauses, accepted, asOf))
	elapsed := count(accepted, asOf)
	paused := pausedDays(spans, count)
	return Summary{
		ElapsedDays: elapsed,
		PausedDays:  paused,
		NetAge:      clamp(elapsed-paused, 0, elapsed),
		DueDay:      dueDay(accepted, in.LimitDays, spans, count),
	}
}

func day(at time.Time) time.Time {
	utc := at.UTC()
	return time.Date(utc.Year(), utc.Month(), utc.Day(), 0, 0, 0, 0, time.UTC)
}

func calendarDays(start, end time.Time) int {
	from := day(start)
	to := day(end)
	if to.Before(from) {
		return 0
	}
	return int(to.Sub(from)/(24*time.Hour)) + 1
}

func clampPauses(pauses []Pause, accepted, asOf time.Time) []span {
	spans := make([]span, 0, len(pauses))
	for _, pause := range pauses {
		end := asOf
		if pause.ClosedAt != nil {
			end = day(*pause.ClosedAt)
		}
		start := day(pause.OpenedAt)
		start = maxTime(start, accepted)
		end = minTime(end, asOf)
		if end.Before(start) {
			continue
		}
		spans = append(spans, span{start: start, end: end})
	}
	return spans
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func mergeSpans(spans []span) []span {
	slices.SortFunc(spans, func(a, b span) int {
		if a.start.Equal(b.start) {
			return a.end.Compare(b.end)
		}
		return a.start.Compare(b.start)
	})
	merged := spans[:0]
	for _, next := range spans {
		if len(merged) == 0 || next.start.After(merged[len(merged)-1].end.AddDate(0, 0, 1)) {
			merged = append(merged, next)
			continue
		}
		if next.end.After(merged[len(merged)-1].end) {
			merged[len(merged)-1].end = next.end
		}
	}
	return merged
}

func pausedDays(spans []span, count func(start, end time.Time) int) int {
	total := 0
	for _, current := range spans {
		total += count(current.start, current.end)
	}
	return total
}

func dueDay(accepted time.Time, limit int, spans []span, count func(start, end time.Time) int) time.Time {
	if limit < 1 {
		return time.Time{}
	}
	remaining := limit
	nextPause := 0
	for cursor := accepted; ; cursor = cursor.AddDate(0, 0, 1) {
		for nextPause < len(spans) && spans[nextPause].end.Before(cursor) {
			nextPause++
		}
		paused := nextPause < len(spans) && !cursor.Before(spans[nextPause].start)
		if paused || count(cursor, cursor) <= 0 {
			continue
		}
		remaining--
		if remaining == 0 {
			return cursor
		}
	}
}

func clamp(value, low, high int) int {
	if value < low {
		return low
	}
	if value > high {
		return high
	}
	return value
}
