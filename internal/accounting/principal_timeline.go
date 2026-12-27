package accounting

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// HoldStops names what active holds stop on a principal timeline segment.
type HoldStops struct {
	StopsInterest   bool
	StopsPenalty    bool
	StopsCollection bool
}

// HoldSlices records the minor units excluded by each kind of stop.
// Concurrent amounts add up to at most the unpaid tax on that day.
type HoldSlices struct {
	Interest   int64
	Penalty    int64
	Collection int64
}

// PrincipalSegment is one run of effective days with the same unpaid tax and
// hold marks. From is inclusive, Until is exclusive and empty when open-ended.
type PrincipalSegment struct {
	From, Until string
	Unpaid      domain.Money
	Stops       HoldStops
	Held        HoldSlices
}

// PrincipalTimeline is a liability's unpaid tax by effective day.
type PrincipalTimeline []PrincipalSegment

type principalChange struct {
	day   string
	delta int64
}

type holdWindow struct {
	from, until string
	amount      *int64
	stops       HoldStops
}

type timelinePoint struct {
	day   string
	minor int64
}

// BuildPrincipalTimeline builds one liability's unpaid tax by effective day
// from journal lines recorded at or before cutoff. Assessed tax takes effect
// on the liability's due date at that cutoff, allocations and their reversals
// on the credit's effective day, and other principal movements on their entry
// day. Hold windows mark the days they cover with what they stop.
func BuildPrincipalTimeline(ctx context.Context, db store.DBTX, pack *countrypack.Pack, liabilityReference string, cutoff time.Time) (PrincipalTimeline, error) {
	if db == nil || pack == nil || strings.TrimSpace(pack.Currency) == "" || cutoff.IsZero() || strings.TrimSpace(liabilityReference) == "" {
		return nil, domain.ErrInvalid
	}
	liabilityID, accountID, err := findTimelineLiability(ctx, db, liabilityReference)
	if err != nil {
		return nil, err
	}
	dueDay, err := liabilityDueDayAt(ctx, db, liabilityID, cutoff)
	if err != nil || dueDay == "" {
		return PrincipalTimeline{}, err
	}
	changes, err := principalChangesAt(ctx, db, liabilityID, dueDay, cutoff)
	if err != nil {
		return nil, err
	}
	holds, err := liabilityHoldWindows(ctx, db, pack, accountID, liabilityID)
	if err != nil {
		return nil, err
	}
	return assemblePrincipalTimeline(pack, dueDay, changes, holds)
}

func findTimelineLiability(ctx context.Context, db store.DBTX, reference string) (int64, int64, error) {
	var id, accountID int64
	err := db.QueryRow(ctx, `SELECT id, account_id FROM liability WHERE liability_reference=$1`, reference).Scan(&id, &accountID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, domain.ErrNotFound
	}
	return id, accountID, err
}

func liabilityDueDayAt(ctx context.Context, db store.DBTX, liabilityID int64, cutoff time.Time) (string, error) {
	var day string
	err := db.QueryRow(ctx, `SELECT to_char(due_on,'YYYY-MM-DD') FROM liability_due_date
		WHERE liability_id=$1 AND recorded_at <= $2
		ORDER BY recorded_at DESC, id DESC LIMIT 1`, liabilityID, cutoff).Scan(&day)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return day, err
}

func principalChangesAt(ctx context.Context, db store.DBTX, liabilityID int64, dueDay string, cutoff time.Time) ([]principalChange, error) {
	rows, err := db.Query(ctx, `SELECT e.kind, to_char(e.effective_on,'YYYY-MM-DD'),
		coalesce(to_char(ac.credit_day,'YYYY-MM-DD'),''), l.side, l.amount_minor
		FROM ledger_line l
		JOIN ledger_entry e ON e.id=l.entry_id
		JOIN ledger_journal j ON j.id=e.journal_id
		LEFT JOIN LATERAL (
			SELECT c.effective_on AS credit_day
			FROM allocation a JOIN credit c ON c.id=a.credit_id
			WHERE a.entry_id=e.id AND a.liability_id=l.liability_id AND a.component=l.component
			ORDER BY a.id LIMIT 1
		) ac ON true
		WHERE l.liability_id=$1 AND l.component='TAXLB' AND j.recorded_at <= $2`, liabilityID, cutoff)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (principalChange, error) {
		var kind, entryDay, creditDay, side string
		var amount int64
		if err := row.Scan(&kind, &entryDay, &creditDay, &side, &amount); err != nil {
			return principalChange{}, err
		}
		day := entryDay
		switch {
		case creditDay != "":
			day = creditDay
		case kind == assessmentKind || kind == assessmentReversalKind:
			day = dueDay
		}
		delta := amount
		if side == creditSide {
			delta = -amount
		}
		return principalChange{day: day, delta: delta}, nil
	})
}

func liabilityHoldWindows(ctx context.Context, db store.DBTX, pack *countrypack.Pack, accountID, liabilityID int64) ([]holdWindow, error) {
	rows, err := db.Query(ctx, `SELECT kind, effective_from, effective_to, amount_minor,
		stops_interest, stops_penalty, stops_collection
		FROM hold
		WHERE (liability_id=$1 OR (liability_id IS NULL AND credit_id IS NULL AND account_id=$2))
			AND (state='active' OR effective_to IS NOT NULL)
		ORDER BY id`, liabilityID, accountID)
	if err != nil {
		return nil, err
	}
	windows, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (holdWindow, error) {
		var kind string
		var from time.Time
		var until *time.Time
		var window holdWindow
		if err := row.Scan(&kind, &from, &until, &window.amount, &window.stops.StopsInterest,
			&window.stops.StopsPenalty, &window.stops.StopsCollection); err != nil {
			return window, err
		}
		window.from, window.until, err = holdWindowDays(pack, kind, from, until)
		return window, err
	})
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(windows, func(window holdWindow) bool { return window.from == "" }), nil
}

func holdWindowDays(pack *countrypack.Pack, kind string, from time.Time, until *time.Time) (string, string, error) {
	if until != nil && !until.After(from) {
		return "", "", nil
	}
	fromDay := countrypack.StatutoryDay(pack, from)
	if until == nil {
		return fromDay, "", nil
	}
	untilDay := countrypack.StatutoryDay(pack, *until)
	// Relief resumes on the lift day even when the effective instant is after midnight.
	if kind != reliefKind && countrypack.StatutoryDay(pack, until.Add(-time.Nanosecond)) == untilDay {
		date, err := time.Parse(time.DateOnly, untilDay)
		if err != nil {
			return "", "", err
		}
		untilDay = date.AddDate(0, 0, 1).Format(time.DateOnly)
	}
	return fromDay, untilDay, nil
}

func assemblePrincipalTimeline(pack *countrypack.Pack, dueDay string, changes []principalChange, holds []holdWindow) (PrincipalTimeline, error) {
	if pack == nil || strings.TrimSpace(pack.Currency) == "" {
		return nil, domain.ErrInvalid
	}
	if _, err := time.Parse(time.DateOnly, dueDay); err != nil {
		return nil, err
	}
	ordered := slices.Clone(changes)
	slices.SortFunc(ordered, func(a, b principalChange) int { return strings.Compare(a.day, b.day) })
	points := principalPoints(dueDay, ordered)
	days := timelineDays(dueDay, points, holds)
	timeline := make(PrincipalTimeline, 0, len(days))
	pointIndex := 0
	for i, day := range days {
		for pointIndex+1 < len(points) && points[pointIndex+1].day <= day {
			pointIndex++
		}
		until := ""
		if i+1 < len(days) {
			until = days[i+1]
		}
		unpaid, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, points[pointIndex].minor)
		if err != nil {
			return nil, err
		}
		stops, held := holdMarksOn(day, holds, points[pointIndex].minor)
		timeline = appendSegment(timeline, PrincipalSegment{
			From: day, Until: until, Unpaid: unpaid, Stops: stops, Held: held,
		})
	}
	return timeline, nil
}

func principalPoints(dueDay string, changes []principalChange) []timelinePoint {
	var minor int64
	index := 0
	for index < len(changes) && changes[index].day <= dueDay {
		minor += changes[index].delta
		index++
	}
	points := []timelinePoint{{day: dueDay, minor: minor}}
	for index < len(changes) {
		day := changes[index].day
		var delta int64
		for index < len(changes) && changes[index].day == day {
			delta += changes[index].delta
			index++
		}
		if delta == 0 {
			continue
		}
		minor += delta
		points = append(points, timelinePoint{day: day, minor: minor})
	}
	return points
}

func timelineDays(dueDay string, points []timelinePoint, holds []holdWindow) []string {
	days := make([]string, 0, len(points)+2*len(holds))
	for _, point := range points {
		days = append(days, point.day)
	}
	for _, window := range holds {
		if window.from > dueDay {
			days = append(days, window.from)
		}
		if window.until != "" && window.until > dueDay {
			days = append(days, window.until)
		}
	}
	slices.Sort(days)
	return slices.Compact(days)
}

func (w holdWindow) covers(day string) bool {
	return w.from <= day && (w.until == "" || day < w.until) && (w.amount == nil || *w.amount > 0)
}

func holdMarksOn(day string, holds []holdWindow, unpaid int64) (HoldStops, HoldSlices) {
	var stops HoldStops
	var held HoldSlices
	for _, window := range holds {
		if !window.covers(day) {
			continue
		}
		slice := unpaid
		if window.amount != nil {
			slice = *window.amount
		}
		if window.stops.StopsInterest {
			stops.StopsInterest = true
			held.Interest += min(slice, unpaid-held.Interest)
		}
		if window.stops.StopsPenalty {
			stops.StopsPenalty = true
			held.Penalty += min(slice, unpaid-held.Penalty)
		}
		if window.stops.StopsCollection {
			stops.StopsCollection = true
			held.Collection += min(slice, unpaid-held.Collection)
		}
	}
	return stops, held
}

func appendSegment(timeline PrincipalTimeline, next PrincipalSegment) PrincipalTimeline {
	if last := len(timeline) - 1; last >= 0 && timeline[last].Until == next.From &&
		timeline[last].Unpaid == next.Unpaid && timeline[last].Stops == next.Stops &&
		timeline[last].Held == next.Held {
		timeline[last].Until = next.Until
		return timeline
	}
	return append(timeline, next)
}
