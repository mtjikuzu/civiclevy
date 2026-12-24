package countrypack

import (
	"fmt"
	"strings"
	"time"
	_ "time/tzdata" // Embed the IANA time zone database so pack zones resolve without system data.
)

// LocalDay returns the statutory local calendar day containing instant in the
// pack's timezone, formatted as YYYY-MM-DD. Filing day arithmetic must use
// this helper rather than formatting a UTC day.
func (p *Pack) LocalDay(instant time.Time) (string, error) {
	loc, err := p.localLocation()
	if err != nil {
		return "", err
	}
	return instant.In(loc).Format(time.DateOnly), nil
}

// LocalDayBounds returns the first and last instant of day (YYYY-MM-DD) in the
// pack's timezone. The bounds are inclusive UTC instants; the last instant is
// the final nanosecond of the local day. A daylight-saving day is 23 or 25
// hours long, and a day that the zone skipped does not exist.
func (p *Pack) LocalDayBounds(day string) (time.Time, time.Time, error) {
	loc, err := p.localLocation()
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	date, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("pack local day: %w", err)
	}
	return localDayBounds(date, loc, day)
}

func (p *Pack) localLocation() (*time.Location, error) {
	if p == nil || strings.TrimSpace(p.Timezone) == "" {
		return nil, fmt.Errorf("pack timezone: missing timezone")
	}
	loc, err := time.LoadLocation(p.Timezone)
	if err != nil {
		return nil, fmt.Errorf("pack timezone: %w", err)
	}
	return loc, nil
}

func localDayBounds(date time.Time, loc *time.Location, day string) (time.Time, time.Time, error) {
	first, last, found := scanLocalDay(date, loc)
	if !found {
		return time.Time{}, time.Time{}, fmt.Errorf("pack local day: %s does not exist in %s", day, loc.String())
	}
	return first.UTC(), last.UTC(), nil
}

func scanLocalDay(date time.Time, loc *time.Location) (time.Time, time.Time, bool) {
	windowEnd := date.Add(48 * time.Hour)
	var first, last time.Time
	found := false
	for cursor := date.Add(-48 * time.Hour); cursor.Before(windowEnd); {
		if segmentFirst, segmentLast, ok := localDaySegment(date, loc, cursor, windowEnd); ok {
			if !found || segmentFirst.Before(first) {
				first = segmentFirst
			}
			if !found || segmentLast.After(last) {
				last = segmentLast
			}
			found = true
		}
		_, segmentEnd := cursor.In(loc).ZoneBounds()
		if !segmentEnd.After(cursor) {
			break
		}
		cursor = segmentEnd
	}
	return first, last, found
}

func localDaySegment(date time.Time, loc *time.Location, cursor, windowEnd time.Time) (time.Time, time.Time, bool) {
	local := cursor.In(loc)
	_, offset := local.Zone()
	_, segmentEnd := local.ZoneBounds()
	upper := windowEnd
	if !segmentEnd.IsZero() && segmentEnd.Before(upper) {
		upper = segmentEnd
	}
	return localDayInSegment(date, offset, cursor, upper)
}

func localDayInSegment(date time.Time, offset int, segmentStart, segmentEnd time.Time) (time.Time, time.Time, bool) {
	dayStart := date.Add(-time.Duration(offset) * time.Second)
	dayEnd := dayStart.Add(24 * time.Hour)
	start := segmentStart
	if dayStart.After(start) {
		start = dayStart
	}
	end := segmentEnd
	if dayEnd.Before(end) {
		end = dayEnd
	}
	if !start.Before(end) {
		return time.Time{}, time.Time{}, false
	}
	return start, end.Add(-time.Nanosecond), true
}
