package accounting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// ReportSnapshots builds the daily arrears and refund age reports off the request path.
type ReportSnapshots struct {
	Store *Store
	Pack  *countrypack.Pack
	Clock clock.Clock
}

// Name identifies the job in the scheduler and the Accounting job history.
func (ReportSnapshots) Name() string { return reportSnapshotsKind }

// RunDaily resumes an unfinished build at its own cutoff, then builds the
// reports for the most recently ended local day.
func (r ReportSnapshots) RunDaily(ctx context.Context, _ string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	day, err := r.Pack.LocalDay(r.Clock.Now())
	if err != nil {
		return err
	}
	date, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return err
	}
	asOf := date.AddDate(0, 0, -1).Format(time.DateOnly)
	w, err := NewJobWorker(ctx, r.Store, r.Clock)
	if err != nil {
		return err
	}
	run, err := scanJob(w.db.QueryRow(ctx, "SELECT "+jobColumns+
		" FROM accounting.job_run WHERE kind=$1 ORDER BY id DESC LIMIT 1", reportSnapshotsKind))
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return err
	}
	if run.ID != 0 && run.State != finished {
		if err := w.Run(ctx, reportSnapshotsKind, run.ID, r.item()); err != nil {
			return err
		}
		if run, err = loadJob(ctx, w.db, run.ID); err != nil {
			return err
		}
	}
	if run.ID != 0 && run.State == finished && run.AsOf == asOf {
		return nil
	}
	run, err = w.Start(ctx, reportSnapshotsKind, asOf, r.Pack.Edition)
	if err != nil {
		return err
	}
	return w.Run(ctx, reportSnapshotsKind, run.ID, r.item())
}

func (r ReportSnapshots) item() JobItem {
	return func(ctx context.Context, tx pgx.Tx, run JobRun) (string, error) {
		if _, err := tx.Exec(ctx, balanceIsolation); err != nil {
			return "", err
		}
		snap, err := r.openBuildingSnapshot(ctx, tx, run)
		if err != nil || snap.State == reportStateComplete {
			return "", err
		}
		after, err := snapshotCheckpoint(run.Checkpoint)
		if err != nil {
			return "", err
		}
		account, found, err := nextReportAccount(ctx, tx, snap.Cutoff, after)
		if err != nil {
			return "", err
		}
		if !found {
			return "", r.finishReports(ctx, tx, snap, run.AsOf[:7])
		}
		added, err := r.accountRows(ctx, tx, account, snap.Cutoff)
		if err != nil {
			return "", err
		}
		merged := mergeReportRows(snap.Rows, added, r.Pack.Accounting.Reports.ArrearsAgeBands)
		if err := updateReportRows(ctx, tx, snap, merged); err != nil {
			return "", err
		}
		return strconv.FormatInt(account.ID, 10), nil
	}
}

// Publish both kinds atomically with the final job checkpoint.
func (r ReportSnapshots) finishReports(ctx context.Context, tx pgx.Tx, arrears reportSnapshotRecord, month string) error {
	if err := r.publishRefundReport(ctx, tx, arrears.Cutoff, month); err != nil {
		return err
	}
	return completeReportSnapshot(ctx, tx, arrears, r.Clock.Now())
}

func (r ReportSnapshots) openBuildingSnapshot(ctx context.Context, tx pgx.Tx, run JobRun) (reportSnapshotRecord, error) {
	if run.Checkpoint != "" {
		return loadBuildingReport(ctx, tx, reportKindArrears)
	}
	cutoff, err := r.reportCutoff(ctx, tx, run)
	if err != nil {
		return reportSnapshotRecord{}, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO report_snapshot (kind,cutoff,state,pack_version,rows)
		VALUES ($1,$2,'building',$3,'[]'::jsonb)
		ON CONFLICT (kind,cutoff) DO NOTHING`, reportKindArrears, cutoff, r.Pack.Edition); err != nil {
		return reportSnapshotRecord{}, err
	}
	snap, err := scanReportSnapshot(tx.QueryRow(ctx, `SELECT `+reportSnapshotColumns+`
		FROM report_snapshot WHERE kind=$1 AND cutoff=$2 FOR UPDATE`, reportKindArrears, cutoff))
	if errors.Is(err, pgx.ErrNoRows) {
		return reportSnapshotRecord{}, errors.New("report snapshot disappeared")
	}
	return snap, err
}

func loadBuildingReport(ctx context.Context, tx pgx.Tx, kind string) (reportSnapshotRecord, error) {
	snap, err := scanReportSnapshot(tx.QueryRow(ctx, `SELECT `+reportSnapshotColumns+`
		FROM report_snapshot WHERE kind=$1 AND state='building'
		ORDER BY cutoff DESC LIMIT 1 FOR UPDATE`, kind))
	if errors.Is(err, pgx.ErrNoRows) {
		return reportSnapshotRecord{}, errors.New("building report snapshot is missing")
	}
	return snap, err
}

// reportCutoff reuses the account snapshots run's frozen cutoff so the report
// is built at the same cutoff as its inputs. A missing run falls back to the
// report run's own frozen cutoff.
func (r ReportSnapshots) reportCutoff(ctx context.Context, tx pgx.Tx, run JobRun) (time.Time, error) {
	var cutoff time.Time
	err := tx.QueryRow(ctx, `SELECT cutoff FROM accounting.job_run
		WHERE kind=$1 AND as_of=$2::date AND state='finished'
		ORDER BY id DESC LIMIT 1`, accountSnapshotsKind, run.AsOf).Scan(&cutoff)
	if errors.Is(err, pgx.ErrNoRows) {
		return run.Cutoff.UTC().Truncate(time.Microsecond), nil
	}
	if err != nil {
		return time.Time{}, err
	}
	return cutoff.UTC().Truncate(time.Microsecond), nil
}

type reportAccount struct {
	ID         int64
	TaxType    string
	TotalMinor int64
}

func nextReportAccount(ctx context.Context, tx pgx.Tx, cutoff time.Time, after int64) (reportAccount, bool, error) {
	var a reportAccount
	var snapshotCutoff time.Time
	err := tx.QueryRow(ctx, `WITH latest AS (
			SELECT DISTINCT ON (account_id) account_id, cutoff, collectable_arrears_minor
			FROM account_snapshot
			WHERE cutoff <= $1
			ORDER BY account_id, cutoff DESC
		)
		SELECT l.account_id, a.tax_type, l.cutoff, l.collectable_arrears_minor
		FROM latest l JOIN taxpayer_account a ON a.id=l.account_id
		WHERE l.account_id > $2
		ORDER BY l.account_id LIMIT 1`, cutoff, after).
		Scan(&a.ID, &a.TaxType, &snapshotCutoff, &a.TotalMinor)
	if errors.Is(err, pgx.ErrNoRows) {
		return reportAccount{}, false, nil
	}
	return a, err == nil, err
}

func completeReportSnapshot(ctx context.Context, tx pgx.Tx, snap reportSnapshotRecord, at time.Time) error {
	tag, err := tx.Exec(ctx, `UPDATE report_snapshot
		SET state='complete', built_at=$3, revision=revision+1
		WHERE kind=$1 AND cutoff=$2 AND state='building'`, snap.Kind, snap.Cutoff, at)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return domain.ErrConflict
	}
	return nil
}

func updateReportRows(ctx context.Context, tx pgx.Tx, snap reportSnapshotRecord, rows []reportRow) error {
	raw, err := json.Marshal(rows)
	if err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE report_snapshot
		SET rows=$3, revision=revision+1
		WHERE kind=$1 AND cutoff=$2 AND state='building'`, snap.Kind, snap.Cutoff, raw)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return domain.ErrConflict
	}
	return nil
}

type reportPeriod struct {
	start, end string
	amount     int64
}

type liabilityStanding struct {
	id                     int64
	periodStart, periodEnd string
	dueDay                 string
	open                   int64
	dispute, held, written int64
}

type reportBuild struct {
	account   reportAccount
	day       string
	cutoff    time.Time
	standings map[int64]*liabilityStanding
}

func (r ReportSnapshots) accountRows(ctx context.Context, tx pgx.Tx, acct reportAccount, cutoff time.Time) ([]reportRow, error) {
	day := countrypack.StatutoryDay(r.Pack, cutoff)
	periods, err := reportPeriods(ctx, tx, acct.ID, cutoff, day)
	if err != nil {
		return nil, err
	}
	var total int64
	for _, period := range periods {
		total += period.amount
	}
	if total != acct.TotalMinor {
		return nil, fmt.Errorf("report account %d arrears %d differ from snapshot %d", acct.ID, total, acct.TotalMinor)
	}
	standings, err := r.liabilityStandings(ctx, tx, acct.ID, cutoff, day)
	if err != nil {
		return nil, err
	}
	build := reportBuild{account: acct, day: day, cutoff: cutoff, standings: standings}
	stock, err := r.stockRows(build, periods)
	if err != nil {
		return nil, err
	}
	flow, err := r.flowRows(ctx, tx, build)
	if err != nil {
		return nil, err
	}
	return append(stock, flow...), nil
}

func reportPeriods(ctx context.Context, tx pgx.Tx, accountID int64, cutoff time.Time, day string) ([]reportPeriod, error) {
	rows, err := tx.Query(ctx, `SELECT to_char(coalesce(d.period_start,c.period_start),'YYYY-MM-DD'),
			to_char(coalesce(d.period_end,c.period_end),'YYYY-MM-DD'),
			sum(CASE WHEN l.side='debit' THEN l.amount_minor ELSE -l.amount_minor END)::bigint
		FROM taxpayer_account a
		JOIN account_chain h ON h.account_id=a.id
		JOIN ledger_journal j ON j.id=h.journal_id
		JOIN ledger_entry e ON e.journal_id=j.id
		JOIN ledger_line l ON l.entry_id=e.id AND l.account_id=a.id
		LEFT JOIN liability d ON d.id=l.liability_id
		LEFT JOIN credit c ON c.id=l.credit_id
		WHERE a.id=$1 AND j.recorded_at <= $2 AND e.effective_on <= $3::date
			AND coalesce(d.period_start,c.period_start) IS NOT NULL
		GROUP BY 1,2
		HAVING sum(CASE WHEN l.side='debit' THEN l.amount_minor ELSE -l.amount_minor END) > 0
		ORDER BY 1,2`, accountID, cutoff, day)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (reportPeriod, error) {
		var p reportPeriod
		err := row.Scan(&p.start, &p.end, &p.amount)
		return p, err
	})
}

type standingRow struct {
	id                 int64
	start, end, dueDay string
	open               int64
}

func (r ReportSnapshots) liabilityStandings(ctx context.Context, tx pgx.Tx, accountID int64, cutoff time.Time, day string) (map[int64]*liabilityStanding, error) {
	rows, err := tx.Query(ctx, `SELECT l.id, to_char(l.period_start,'YYYY-MM-DD'), to_char(l.period_end,'YYYY-MM-DD'),
			coalesce((SELECT to_char(d.due_on,'YYYY-MM-DD') FROM liability_due_date d
				WHERE d.liability_id=l.id AND d.recorded_at <= $2
				ORDER BY d.recorded_at DESC, d.id DESC LIMIT 1), to_char(l.period_end,'YYYY-MM-DD')),
			greatest(coalesce((SELECT sum(CASE WHEN ll.side='debit' THEN ll.amount_minor ELSE -ll.amount_minor END)
				FROM ledger_line ll JOIN ledger_entry e ON e.id=ll.entry_id JOIN ledger_journal j ON j.id=e.journal_id
				WHERE ll.liability_id=l.id AND j.recorded_at <= $2 AND e.effective_on <= $3::date),0),0)::bigint
		FROM liability l
		WHERE l.account_id=$1
			AND EXISTS (SELECT FROM ledger_line ll JOIN ledger_entry e ON e.id=ll.entry_id
				JOIN ledger_journal j ON j.id=e.journal_id
				WHERE ll.liability_id=l.id AND j.recorded_at <= $2)
		ORDER BY l.id`, accountID, cutoff, day)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (standingRow, error) {
		var s standingRow
		err := row.Scan(&s.id, &s.start, &s.end, &s.dueDay, &s.open)
		return s, err
	})
	if err != nil {
		return nil, err
	}
	standings := make(map[int64]*liabilityStanding, len(list))
	for _, s := range list {
		standings[s.id] = &liabilityStanding{
			id: s.id, periodStart: s.start, periodEnd: s.end, dueDay: s.dueDay, open: s.open,
		}
	}
	if err := r.applyHolds(ctx, tx, accountID, day, standings); err != nil {
		return nil, err
	}
	if err := r.applyWriteOffs(ctx, tx, accountID, cutoff, standings); err != nil {
		return nil, err
	}
	return standings, nil
}

type holdRow struct {
	liability pgtype.Int8
	kind      string
	amount    pgtype.Int8
}

func (r ReportSnapshots) applyHolds(ctx context.Context, tx pgx.Tx, accountID int64, day string, standings map[int64]*liabilityStanding) error {
	rows, err := tx.Query(ctx, `SELECT h.liability_id, h.kind, h.amount_minor
		FROM hold h
		WHERE h.account_id=$1 AND h.state='active' AND h.stops_collection
			AND (h.effective_from AT TIME ZONE coalesce(nullif($3::text,''),'UTC'))::date <= $2::date
			AND (h.effective_to IS NULL
				OR (h.effective_to AT TIME ZONE coalesce(nullif($3::text,''),'UTC'))::date >= $2::date)`,
		accountID, day, r.Pack.Timezone)
	if err != nil {
		return err
	}
	holds, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (holdRow, error) {
		var h holdRow
		err := row.Scan(&h.liability, &h.kind, &h.amount)
		return h, err
	})
	if err != nil {
		return err
	}
	coverage := holdCoverageSet{}
	for _, h := range holds {
		coverage.add(h)
	}
	for _, s := range standings {
		s.dispute = coverage.cover(s.open, true, s.id)
		s.held = coverage.cover(s.open, false, s.id)
	}
	return nil
}

type holdCoverageSet struct {
	allForKind   [2]bool
	fullForLiab  [2]map[int64]bool
	totalForLiab [2]map[int64]int64
}

func kindIndex(dispute bool) int {
	if dispute {
		return 0
	}
	return 1
}

func (c *holdCoverageSet) add(h holdRow) {
	dispute := h.kind == "dispute"
	idx := kindIndex(dispute)
	if !h.liability.Valid {
		c.allForKind[idx] = true
		return
	}
	if c.fullForLiab[idx] == nil {
		c.fullForLiab[idx] = make(map[int64]bool)
		c.totalForLiab[idx] = make(map[int64]int64)
	}
	id := h.liability.Int64
	if !h.amount.Valid {
		c.fullForLiab[idx][id] = true
		return
	}
	c.totalForLiab[idx][id] += h.amount.Int64
}

func (c *holdCoverageSet) cover(open int64, dispute bool, liabilityID int64) int64 {
	if open <= 0 {
		return 0
	}
	idx := kindIndex(dispute)
	if c.allForKind[idx] || c.fullForLiab[idx][liabilityID] {
		return open
	}
	return min(c.totalForLiab[idx][liabilityID], open)
}

func (r ReportSnapshots) applyWriteOffs(ctx context.Context, tx pgx.Tx, accountID int64, cutoff time.Time, standings map[int64]*liabilityStanding) error {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass('accounting.write_off') IS NOT NULL`).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return nil
	}
	rows, err := tx.Query(ctx, `SELECT w.liability_id, coalesce(sum(w.amount_minor),0)::bigint
		FROM accounting.write_off w
		JOIN liability l ON l.id=w.liability_id
		JOIN ledger_entry e ON e.id=w.entry_id
		JOIN ledger_journal j ON j.id=e.journal_id
		WHERE l.account_id=$1 AND w.reinstated_by_entry_id IS NULL AND j.recorded_at <= $2
		GROUP BY w.liability_id`, accountID, cutoff)
	if err != nil {
		return err
	}
	type writeRow struct {
		id, amount int64
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (writeRow, error) {
		var w writeRow
		err := row.Scan(&w.id, &w.amount)
		return w, err
	})
	if err != nil {
		return err
	}
	for _, w := range list {
		if s := standings[w.id]; s != nil {
			s.written = min(w.amount, s.open)
		}
	}
	return nil
}

func (r ReportSnapshots) stockRows(b reportBuild, periods []reportPeriod) ([]reportRow, error) {
	bands := r.Pack.Accounting.Reports.ArrearsAgeBands
	rows := make([]reportRow, 0, len(periods))
	for _, period := range periods {
		var written, disputed, held int64
		refDay := ""
		for _, s := range b.standings {
			if s.open <= 0 || s.periodStart != period.start || s.periodEnd != period.end {
				continue
			}
			if refDay == "" || s.dueDay < refDay {
				refDay = s.dueDay
			}
			written += s.written
			disputed += s.dispute
			held += s.held
		}
		if refDay == "" {
			refDay = period.end
		}
		band, err := ageBandFor(b.day, refDay, bands)
		if err != nil {
			return nil, err
		}
		addPeriodStock(&rows, b.account.TaxType, band, period.amount, [3]int64{written, disputed, held})
	}
	return rows, nil
}

func addPeriodStock(rows *[]reportRow, taxType, band string, amount int64, coverage [3]int64) {
	written := min(amount, coverage[0])
	amount -= written
	disputed := min(amount, coverage[1])
	amount -= disputed
	held := min(amount, coverage[2])
	amount -= held
	addStockRow(rows, taxType, band, categoryWrittenOff, written)
	addStockRow(rows, taxType, band, categoryDisputed, disputed)
	addStockRow(rows, taxType, band, categoryHeld, held)
	addStockRow(rows, taxType, band, categoryCollectable, amount)
}

func addStockRow(rows *[]reportRow, taxType, band, category string, amount int64) {
	if amount == 0 {
		return
	}
	*rows = append(*rows, reportRow{
		Section: reportStockSection, TaxType: taxType, AgeBand: band, Category: category, AmountMinor: amount,
	})
}

func addFlowRow(rows *[]reportRow, taxType, band, category string, raised, cleared int64) {
	if raised == 0 && cleared == 0 {
		return
	}
	*rows = append(*rows, reportRow{
		Section: reportFlowSection, TaxType: taxType, AgeBand: band, Category: category,
		RaisedMinor: raised, ClearedMinor: cleared,
	})
}

func (r ReportSnapshots) flowRows(ctx context.Context, tx pgx.Tx, b reportBuild) ([]reportRow, error) {
	monthStart, err := r.monthStartInstant(b.day)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT ll.liability_id,
			coalesce(sum(CASE WHEN ll.side='debit' THEN ll.amount_minor ELSE 0 END),0)::bigint,
			coalesce(sum(CASE WHEN ll.side='credit' THEN ll.amount_minor ELSE 0 END),0)::bigint
		FROM ledger_line ll JOIN ledger_entry e ON e.id=ll.entry_id JOIN ledger_journal j ON j.id=e.journal_id
		WHERE ll.account_id=$1 AND ll.liability_id IS NOT NULL
			AND j.recorded_at >= $2 AND j.recorded_at <= $3
		GROUP BY ll.liability_id
		ORDER BY ll.liability_id`, b.account.ID, monthStart, b.cutoff)
	if err != nil {
		return nil, err
	}
	type flowTotal struct {
		id, raised, cleared int64
	}
	totals, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (flowTotal, error) {
		var f flowTotal
		err := row.Scan(&f.id, &f.raised, &f.cleared)
		return f, err
	})
	if err != nil {
		return nil, err
	}
	bands := r.Pack.Accounting.Reports.ArrearsAgeBands
	out := make([]reportRow, 0, len(totals))
	for _, f := range totals {
		s := b.standings[f.id]
		if s == nil {
			continue
		}
		band, err := ageBandFor(b.day, s.dueDay, bands)
		if err != nil {
			return nil, err
		}
		addFlowRow(&out, b.account.TaxType, band, standingCategory(s), f.raised, f.cleared)
	}
	return out, nil
}

func (r ReportSnapshots) monthStartInstant(day string) (time.Time, error) {
	first, _, err := r.Pack.LocalDayBounds(day[:7] + "-01")
	return first, err
}

func standingCategory(s *liabilityStanding) string {
	switch {
	case s.written > 0:
		return categoryWrittenOff
	case s.dispute > 0:
		return categoryDisputed
	case s.held > 0:
		return categoryHeld
	default:
		return categoryCollectable
	}
}

func ageBandFor(day, refDay string, bands []countrypack.AgeBand) (string, error) {
	if len(bands) == 0 {
		return "", domain.ErrInvalid
	}
	cutoffDay, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return "", err
	}
	reference, err := time.Parse(time.DateOnly, refDay)
	if err != nil {
		return "", err
	}
	age := int(cutoffDay.Sub(reference) / (24 * time.Hour))
	if age < 0 {
		age = 0
	}
	return reportBandCode(age, bands), nil
}

func reportBandCode(age int, bands []countrypack.AgeBand) string {
	for _, band := range bands {
		if age >= band.FromDays && (band.ToDays == nil || age <= *band.ToDays) {
			return band.Code
		}
	}
	return bands[len(bands)-1].Code
}
