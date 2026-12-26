package filing

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/jobs"
)

// JobPerformanceSnapshot is the claimed job that builds filing performance
// snapshots off the request path.
const JobPerformanceSnapshot = "filing_performance_snapshot"

// Performance measures reported for each tax type and segment in one
// reporting period. Each row carries an exact numerator and denominator.
const (
	PerformanceMeasureObligationsDue          = "obligations_due"
	PerformanceMeasureFiledOnTime             = "filed_on_time"
	PerformanceMeasureFiledLate               = "filed_late"
	PerformanceMeasureUnfiled                 = "unfiled"
	PerformanceMeasureFiledElectronically     = "filed_electronically"
	PerformanceMeasureNil                     = "nil"
	PerformanceMeasureChronicNilRegistrations = "chronic_nil_registrations"
	PerformanceMeasureAutoCorrected           = "auto_corrected"
	PerformanceMeasureDeemed                  = "deemed"
	PerformanceMeasureDeemedReplaced          = "deemed_replaced"
)

// chronicNilThreshold is the reference pack's run length that marks a nil
// streak as chronic (FIL-005). A registration with that many consecutive nil
// returns is counted once in its reporting period.
const chronicNilThreshold = 6

// PerformanceRow is one exact count for a performance measure in a reporting
// period, tax type and segment.
type PerformanceRow struct {
	Period      string
	TaxType     string
	Segment     string
	Measure     string
	Numerator   int64
	Denominator int64
}

// PerformanceChannelRow counts first filings by channel in a single office
// and return type. Each paper duration has its own sum and observation count.
type PerformanceChannelRow struct {
	TaxType      string           `json:"tax_type"`
	Segment      string           `json:"segment"`
	Office       string           `json:"office"`
	ReturnType   string           `json:"return_type"`
	Filed        int64            `json:"filed"`
	Electronic   int64            `json:"electronic"`
	ByChannel    map[string]int64 `json:"by_channel"`
	CaptureDays  int64            `json:"capture_days"`
	CaptureCount int64            `json:"capture_count"`
	PostingDays  int64            `json:"posting_days"`
	PostingCount int64            `json:"posting_count"`
}

// PerformanceSnapshot is one complete performance snapshot for a reporting
// period. Cutoff is the frozen input boundary and BuiltAt is when the snapshot
// was built.
type PerformanceSnapshot struct {
	Period      string
	Cutoff      time.Time
	BuiltAt     time.Time
	Complete    bool
	Rows        []PerformanceRow
	ChannelRows []PerformanceChannelRow
}

// PerformanceQueryer is the database capability the snapshot reader uses.
type PerformanceQueryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// PerformancePeriod returns the calendar-quarter reporting period containing a
// statutory local day, formatted YYYY-Qn.
func PerformancePeriod(day string) (string, error) {
	parsed, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return "", fmt.Errorf("performance period day %q: %w", day, err)
	}
	quarter := (int(parsed.Month())-1)/3 + 1
	return fmt.Sprintf("%04d-Q%d", parsed.Year(), quarter), nil
}

// PerformancePeriodBounds returns the inclusive start and exclusive end days
// of a reporting period.
func PerformancePeriodBounds(period string) (string, string, error) {
	if len(period) != 7 || period[4] != '-' || period[5] != 'Q' {
		return "", "", fmt.Errorf("performance period %q is not YYYY-Qn", period)
	}
	year, err := strconv.Atoi(period[:4])
	if err != nil {
		return "", "", fmt.Errorf("performance period %q has no valid year", period)
	}
	quarter := int(period[6] - '0')
	if quarter < 1 || quarter > 4 || period[6] < '1' || period[6] > '4' {
		return "", "", fmt.Errorf("performance period %q has no valid quarter", period)
	}
	start := time.Date(year, time.Month((quarter-1)*3+1), 1, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 3, 0)
	return start.Format(time.DateOnly), end.Format(time.DateOnly), nil
}

// RunPerformanceSnapshot claims and runs the performance snapshot stage for
// the clock's statutory local day. It builds one complete snapshot for every
// reporting period that has due obligations up to the current quarter.
func (d *Daily) RunPerformanceSnapshot(ctx context.Context) error {
	if err := d.validate(); err != nil {
		return err
	}
	return d.runStage(ctx, JobPerformanceSnapshot, d.runPerformanceSnapshot)
}

func (d *Daily) runPerformanceSnapshot(ctx context.Context, lease *jobs.Lease,
	cutoffDay string, cutoff time.Time,
) error {
	progress, err := d.claimedProgress(ctx, lease)
	if err != nil {
		return err
	}
	periods, err := d.performancePeriods(ctx, cutoffDay)
	if err != nil {
		return err
	}
	skip := int(progress)
	if skip < 0 {
		skip = 0
	}
	if skip > len(periods) {
		skip = len(periods)
	}
	for _, period := range periods[skip:] {
		builtAt := d.clock.Now().UTC()
		if err := d.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			if err := buildPerformanceSnapshot(ctx, tx, period, cutoffDay, d.pack.Timezone, cutoff, builtAt); err != nil {
				return err
			}
			return lease.Advance(ctx, tx)
		}); err != nil {
			return err
		}
	}
	return nil
}

func (d *Daily) performancePeriods(ctx context.Context, cutoffDay string) ([]string, error) {
	current, err := PerformancePeriod(cutoffDay)
	if err != nil {
		return nil, err
	}
	_, currentEnd, err := PerformancePeriodBounds(current)
	if err != nil {
		return nil, err
	}
	rows, err := d.store.Query(ctx,
		`SELECT DISTINCT effective_due_date FROM obligation
		 WHERE state NOT IN ($1, $2) AND effective_due_date < $3
		 ORDER BY effective_due_date`,
		ObligationCancelled, ObligationWaived, currentEnd)
	if err != nil {
		return nil, fmt.Errorf("list performance snapshot periods: %w", err)
	}
	defer rows.Close()
	seen := map[string]bool{}
	var periods []string
	for rows.Next() {
		var dueDay string
		if err := rows.Scan(&dueDay); err != nil {
			return nil, fmt.Errorf("scan performance snapshot period day: %w", err)
		}
		period, err := PerformancePeriod(dueDay)
		if err != nil {
			return nil, err
		}
		if !seen[period] {
			seen[period] = true
			periods = append(periods, period)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate performance snapshot period days: %w", err)
	}
	return periods, nil
}

func buildPerformanceSnapshot(ctx context.Context, tx pgx.Tx,
	period, cutoffDay, timezone string, cutoff, builtAt time.Time,
) error {
	start, end, err := PerformancePeriodBounds(period)
	if err != nil {
		return err
	}
	var snapshotID int64
	if err := tx.QueryRow(ctx,
		`INSERT INTO performance_snapshot (period, cutoff, built_at, complete)
		 VALUES ($1, $2, $3, false) RETURNING id`,
		period, cutoff.UTC(), builtAt.UTC()).Scan(&snapshotID); err != nil {
		return fmt.Errorf("create performance snapshot for %s: %w", period, err)
	}
	if _, err := tx.Exec(ctx, insertPerformanceSnapshotRowsSQL,
		snapshotID, period, start, end, cutoff.UTC(), cutoffDay, chronicNilThreshold, timezone); err != nil {
		return fmt.Errorf("build performance snapshot rows for %s: %w", period, err)
	}
	tag, err := tx.Exec(ctx,
		`UPDATE performance_snapshot SET complete = true
		 WHERE id = $1 AND complete = false`, snapshotID)
	if err != nil {
		return fmt.Errorf("complete performance snapshot for %s: %w", period, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("complete performance snapshot for %s: snapshot disappeared", period)
	}
	return nil
}

// LoadLatestCompletePerformanceSnapshot returns the latest complete snapshot
// for a reporting period. An incomplete or missing build returns found false,
// so a reader never sees a snapshot that is not marked complete.
func LoadLatestCompletePerformanceSnapshot(ctx context.Context,
	q PerformanceQueryer, period string,
) (PerformanceSnapshot, bool, error) {
	if q == nil {
		return PerformanceSnapshot{}, false, errors.New("performance snapshot reader unavailable")
	}
	if _, _, err := PerformancePeriodBounds(period); err != nil {
		return PerformanceSnapshot{}, false, err
	}
	var id int64
	var snapshot PerformanceSnapshot
	err := q.QueryRow(ctx,
		`SELECT id, period, cutoff, built_at, complete
		 FROM performance_snapshot
		 WHERE period = $1 AND complete = true
		 ORDER BY cutoff DESC, built_at DESC, id DESC LIMIT 1`, period).
		Scan(&id, &snapshot.Period, &snapshot.Cutoff, &snapshot.BuiltAt, &snapshot.Complete)
	if errors.Is(err, pgx.ErrNoRows) {
		return PerformanceSnapshot{}, false, nil
	}
	if err != nil {
		return PerformanceSnapshot{}, false, fmt.Errorf("load performance snapshot for %s: %w", period, err)
	}
	rows, err := q.Query(ctx,
		`SELECT period, tax_type, segment, measure, numerator, denominator
		 FROM performance_snapshot_row WHERE snapshot = $1
		 ORDER BY tax_type, segment, measure`, id)
	if err != nil {
		return PerformanceSnapshot{}, false, fmt.Errorf("load performance snapshot rows for %s: %w", period, err)
	}
	defer rows.Close()
	for rows.Next() {
		var row PerformanceRow
		if err := rows.Scan(&row.Period, &row.TaxType, &row.Segment, &row.Measure,
			&row.Numerator, &row.Denominator); err != nil {
			return PerformanceSnapshot{}, false, fmt.Errorf("scan performance snapshot row: %w", err)
		}
		snapshot.Rows = append(snapshot.Rows, row)
	}
	if err := rows.Err(); err != nil {
		return PerformanceSnapshot{}, false, fmt.Errorf("iterate performance snapshot rows: %w", err)
	}
	channels, err := q.Query(ctx,
		`SELECT tax_type, segment, office, return_type, filed, electronic, by_channel,
		        capture_days, capture_count, posting_days, posting_count
		 FROM performance_snapshot_channel WHERE snapshot = $1
		 ORDER BY tax_type, segment, office, return_type`, id)
	if err != nil {
		return PerformanceSnapshot{}, false, fmt.Errorf("load performance channels: %w", err)
	}
	snapshot.ChannelRows, err = pgx.CollectRows(channels, pgx.RowToStructByPos[PerformanceChannelRow])
	if err != nil {
		return PerformanceSnapshot{}, false, fmt.Errorf("scan performance channels: %w", err)
	}
	snapshot.Cutoff = snapshot.Cutoff.UTC()
	snapshot.BuiltAt = snapshot.BuiltAt.UTC()
	return snapshot, true, nil
}

const insertPerformanceSnapshotRowsSQL = `
WITH base AS (
    SELECT o.reference, o.registration_reference, o.effective_due_date, o.return_type,
           COALESCE(rv.office, '') AS office,
           COALESCE(NULLIF(rv.tax_type, ''), 'unknown') AS tax_type,
           COALESCE(rv.segment, '') AS segment
    FROM obligation o
    LEFT JOIN registration_view rv
      ON rv.registration_reference = o.registration_reference
    WHERE o.effective_due_date >= $3
      AND o.effective_due_date < $4
      AND o.state NOT IN ('cancelled', 'waived')
),
accepted AS (
    SELECT tr.obligation, v."return", v.version_no, v.kind, v.state,
           v.channel, v.nil, v.filed_at, v.filed_on
    FROM return_version v
    JOIN tax_return tr ON tr.reference = v."return"
    WHERE tr.obligation IN (SELECT reference FROM base)
      AND v.kind <> 'deemed'
      AND v.state NOT IN ('rejected', 'withdrawn')
      AND v.filed_at <= $5
),
first_version AS (
    SELECT DISTINCT ON (obligation) obligation, "return", version_no, filed_at, filed_on, channel
    FROM accepted
    ORDER BY obligation, filed_at, version_no
),
-- An active receipt establishes filing even before capture. Once captured,
-- the linked version supplies the capture instant, including after correction.
paper AS (
    SELECT d.obligation, d.office, d.stamp_date, d.resulting_return, d.resulting_version
    FROM paper_document d
    JOIN filing_receipt r ON r.reference = d.receipt
    LEFT JOIN return_version v ON v."return" = d.resulting_return AND v.version_no = d.resulting_version
    WHERE d.obligation IN (SELECT reference FROM base)
      AND d.state NOT IN ('corrected', 'discarded')
      AND r.issued_at <= $5 AND (r.revoked_at IS NULL OR r.revoked_at > $5)
      AND (v.filed_at IS NULL OR v.filed_at > $5 OR v.state NOT IN ('rejected', 'withdrawn'))
),
first_filed AS (
    SELECT b.reference AS obligation, b.tax_type, b.segment, b.return_type,
           COALESCE(p.office, b.office) AS office,
           COALESCE(f.filed_on, p.stamp_date) AS filed_on,
           COALESCE(f.channel, 'counter') AS channel,
           f."return", f.version_no, f.filed_at
    FROM base b
    LEFT JOIN first_version f ON f.obligation = b.reference
    LEFT JOIN paper p ON p.obligation = b.reference AND
        (f.obligation IS NULL OR (p.resulting_return = f."return" AND p.resulting_version = f.version_no))
    WHERE f.obligation IS NOT NULL OR p.obligation IS NOT NULL
),
-- Count only the first acknowledgement, even when an automatic correction
-- posted instead of the original or a later amendment also posted.
channel_totals AS (
    SELECT tax_type, segment, office, return_type, channel, count(*) AS filings,
           sum((filed_at AT TIME ZONE $8)::date - filed_on::date) FILTER (WHERE channel = 'counter') AS capture_days,
           count(filed_at) FILTER (WHERE channel = 'counter') AS capture_count,
           sum((posted_at AT TIME ZONE $8)::date - filed_on::date) AS posting_days,
           count(posted_at) AS posting_count
    FROM first_filed f
    LEFT JOIN LATERAL (
        SELECT min(h.recorded_at) AS posted_at FROM return_version_history h
        WHERE f.channel = 'counter' AND h."return" = f."return" AND h.version_no >= f.version_no
          AND h.to_state = 'posted' AND h.recorded_at <= $5
    ) post ON true
    GROUP BY tax_type, segment, office, return_type, channel
),
save_channels AS (
    INSERT INTO performance_snapshot_channel
        (snapshot, tax_type, segment, office, return_type, filed, electronic, by_channel,
         capture_days, capture_count, posting_days, posting_count)
    SELECT $1, tax_type, segment, office, return_type, sum(filings),
           COALESCE(sum(filings) FILTER (WHERE channel <> 'counter'), 0),
           jsonb_object_agg(channel, filings),
           COALESCE(sum(capture_days), 0), sum(capture_count),
           COALESCE(sum(posting_days), 0), sum(posting_count)
    FROM channel_totals
    GROUP BY tax_type, segment, office, return_type
),
latest_filed AS (
    SELECT DISTINCT ON (obligation) obligation, nil
    FROM accepted
    ORDER BY obligation, version_no DESC, filed_at DESC
),
flags AS (
    SELECT b.tax_type, b.segment, b.registration_reference,
           COALESCE(f.filed_on <= b.effective_due_date, false) AS on_time,
           COALESCE(f.filed_on > b.effective_due_date, false) AS late,
           (f.obligation IS NULL) AS unfiled,
           (f.obligation IS NOT NULL AND f.channel <> 'counter') AS electronic,
           COALESCE(l.nil, false) AS nil_filed,
           EXISTS (SELECT 1 FROM accepted a
                   WHERE a.obligation = b.reference AND a.kind = 'auto_correction') AS auto_corrected,
           EXISTS (SELECT 1 FROM return_version dv
                   JOIN tax_return dtr ON dtr.reference = dv."return"
                   WHERE dtr.obligation = b.reference AND dv.kind = 'deemed'
                     AND dv.state NOT IN ('rejected', 'withdrawn')
                     AND dv.filed_at <= $5) AS deemed,
           EXISTS (SELECT 1 FROM return_version rv
                   JOIN tax_return rtr ON rtr.reference = rv."return"
                   WHERE rtr.obligation = b.reference AND rv.kind = 'deemed'
                     AND rv.state = 'replaced'
                     AND rv.filed_at <= $5) AS deemed_replaced
    FROM base b
    LEFT JOIN first_filed f ON f.obligation = b.reference
    LEFT JOIN latest_filed l ON l.obligation = b.reference
),
reg_obligations AS (
    SELECT o.reference, o.registration_reference, o.return_type, o.period_start
    FROM obligation o
    WHERE o.registration_reference IN (SELECT registration_reference FROM base)
      AND o.state NOT IN ('cancelled', 'waived')
      AND o.effective_due_date <= $6
),
nil_latest AS (
    SELECT DISTINCT ON (tr.obligation) tr.obligation, v.nil
    FROM return_version v
    JOIN tax_return tr ON tr.reference = v."return"
    WHERE tr.obligation IN (SELECT reference FROM reg_obligations)
      AND v.kind <> 'deemed'
      AND v.state NOT IN ('rejected', 'withdrawn')
      AND v.filed_at <= $5
    ORDER BY tr.obligation, v.version_no DESC, v.filed_at DESC
),
nil_status AS (
    SELECT o.registration_reference, o.return_type, o.period_start,
           CASE WHEN lf.obligation IS NULL THEN 'unfiled'
                WHEN lf.nil THEN 'nil'
                ELSE 'other' END AS kind
    FROM reg_obligations o
    LEFT JOIN nil_latest lf ON lf.obligation = o.reference
),
nil_numbered AS (
    SELECT registration_reference, return_type, kind,
           row_number() OVER (PARTITION BY registration_reference, return_type
                              ORDER BY period_start) AS seq
    FROM nil_status
),
nil_groups AS (
    SELECT registration_reference, return_type, kind,
           seq - row_number() OVER (PARTITION BY registration_reference, return_type, kind
                                    ORDER BY seq) AS grp
    FROM nil_numbered
),
chronic AS (
    SELECT DISTINCT registration_reference
    FROM nil_groups
    WHERE kind = 'nil'
    GROUP BY registration_reference, return_type, grp
    HAVING count(*) >= $7
),
grouped AS (
    SELECT tax_type, segment,
           count(*) AS due,
           count(*) FILTER (WHERE on_time) AS on_time,
           count(*) FILTER (WHERE late) AS late,
           count(*) FILTER (WHERE unfiled) AS unfiled,
           count(*) FILTER (WHERE electronic) AS electronic,
           count(*) FILTER (WHERE nil_filed) AS nil_filed,
           count(*) FILTER (WHERE auto_corrected) AS auto_corrected,
           count(*) FILTER (WHERE deemed) AS deemed,
           count(*) FILTER (WHERE deemed_replaced) AS deemed_replaced
    FROM flags
    GROUP BY tax_type, segment
),
chronic_grouped AS (
    SELECT b.tax_type, b.segment,
           count(DISTINCT b.registration_reference) AS chronic_registrations
    FROM base b
    JOIN chronic c ON c.registration_reference = b.registration_reference
    GROUP BY b.tax_type, b.segment
),
measures(ord, measure) AS (
    VALUES (1, 'obligations_due'), (2, 'filed_on_time'), (3, 'filed_late'),
           (4, 'unfiled'), (5, 'filed_electronically'), (6, 'nil'),
           (7, 'chronic_nil_registrations'), (8, 'auto_corrected'),
           (9, 'deemed'), (10, 'deemed_replaced')
)
INSERT INTO performance_snapshot_row
    (snapshot, period, tax_type, segment, measure, numerator, denominator)
SELECT $1, $2, g.tax_type, g.segment, m.measure,
       CASE m.measure
           WHEN 'obligations_due' THEN g.due
           WHEN 'filed_on_time' THEN g.on_time
           WHEN 'filed_late' THEN g.late
           WHEN 'unfiled' THEN g.unfiled
           WHEN 'filed_electronically' THEN g.electronic
           WHEN 'nil' THEN g.nil_filed
           WHEN 'chronic_nil_registrations' THEN COALESCE(cg.chronic_registrations, 0)
           WHEN 'auto_corrected' THEN g.auto_corrected
           WHEN 'deemed' THEN g.deemed
           WHEN 'deemed_replaced' THEN g.deemed_replaced
       END,
       g.due
FROM grouped g
LEFT JOIN chronic_grouped cg
  ON cg.tax_type = g.tax_type AND cg.segment = g.segment
CROSS JOIN measures m
ORDER BY g.tax_type, g.segment, m.ord
`
