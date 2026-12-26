package accounting

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const periodTotals = "period_totals"

// RunPeriodTotals catches up at startup and polls independently of delivery.
// Another instance may already hold the lease for the same run.
func (w *JobWorker) RunPeriodTotals(ctx context.Context, pack *countrypack.Pack, logger *slog.Logger) {
	for ctx.Err() == nil {
		if err := w.ExtendPeriodTotals(ctx, pack); err != nil && !errors.Is(err, domain.ErrConflict) {
			logger.ErrorContext(ctx, "period totals failed", slog.Any("error", err))
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

// ExtendPeriodTotals resumes an unfinished run or counts the next window.
// Each item is one page of whole journals, including any with no lines.
func (w *JobWorker) ExtendPeriodTotals(ctx context.Context, pack *countrypack.Pack) error {
	id, err := w.periodTotalRun(ctx, pack)
	if err != nil || id == 0 {
		return err
	}
	return w.Run(ctx, periodTotals, id, func(ctx context.Context, tx pgx.Tx, run JobRun) (string, error) {
		return extendPeriodPage(ctx, tx, run, 250)
	})
}

func (w *JobWorker) periodTotalRun(ctx context.Context, pack *countrypack.Pack) (int64, error) {
	var id int64
	var pending bool
	err := w.db.QueryRow(ctx, `WITH latest AS (
		SELECT id, state, through_journal_id FROM job_run WHERE kind=$1 ORDER BY id DESC LIMIT 1
	)
	SELECT coalesce((SELECT id FROM latest WHERE state <> 'finished'), 0),
		EXISTS (SELECT FROM ledger_journal WHERE id > coalesce((SELECT through_journal_id FROM latest), 0))`,
		periodTotals).Scan(&id, &pending)
	if err != nil || id != 0 || !pending {
		return id, err
	}

	err = w.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		// Only hold the writer barrier while fixing the window, never
		// while folding lines. Read again after any competing claim.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('accounting.journal_window', 0))`); err != nil {
			return err
		}
		now := w.clock.Now()
		through, err := periodWindow(ctx, tx, now)
		if err != nil || through == 0 {
			return err
		}
		day, err := pack.LocalDay(now)
		if err != nil {
			return err
		}
		run, err := insertJob(ctx, tx, periodTotals, day, pack.Edition, now, &through)
		id = run.ID
		return err
	})
	return id, err
}

// A later ID can have an earlier recording time. Stop before the first
// future journal instead of stepping over it. Bound the scan per run.
func periodWindow(ctx context.Context, tx pgx.Tx, cutoff time.Time) (int64, error) {
	var through int64
	err := tx.QueryRow(ctx, `WITH latest AS (
		SELECT state, through_journal_id FROM job_run WHERE kind=$1 ORDER BY id DESC LIMIT 1
	), candidates AS (
		SELECT id, bool_and(recorded_at <= $2) OVER (ORDER BY id) AS ready
		FROM ledger_journal
		WHERE id > coalesce((SELECT through_journal_id FROM latest), 0)
			AND NOT EXISTS (SELECT FROM latest WHERE state <> 'finished')
		ORDER BY id LIMIT 10000
	)
	SELECT coalesce(max(id), 0) FROM candidates WHERE ready`, periodTotals, cutoff).Scan(&through)
	return through, err
}

func extendPeriodPage(ctx context.Context, tx pgx.Tx, run JobRun, limit int) (string, error) {
	var key string
	err := tx.QueryRow(ctx, `WITH page AS (
		SELECT id, posting_period FROM ledger_journal
		WHERE id > coalesce(nullif($1, '')::bigint, (
			SELECT through_journal_id FROM job_run WHERE kind=$2 AND id < $3 ORDER BY id DESC LIMIT 1
		), 0) AND id <= (SELECT through_journal_id FROM job_run WHERE id=$3)
		ORDER BY id LIMIT $4
	), applied AS (
		INSERT INTO period_total AS t
			(period, ledger_account, tax_type, debit_minor, credit_minor, built_through_journal_id)
		SELECT j.posting_period, l.ledger_account, coalesce(nullif(l.tax_type,''), a.tax_type, ''),
			coalesce(sum(l.amount_minor) FILTER (WHERE l.side='debit'), 0),
			coalesce(sum(l.amount_minor) FILTER (WHERE l.side='credit'), 0), max(j.id)
		FROM page j JOIN ledger_entry e ON e.journal_id=j.id
		JOIN ledger_line l ON l.entry_id=e.id
		LEFT JOIN taxpayer_account a ON a.id=l.account_id
		GROUP BY 1,2,3
		ON CONFLICT (period, ledger_account, tax_type) DO UPDATE SET
			debit_minor=t.debit_minor + excluded.debit_minor,
			credit_minor=t.credit_minor + excluded.credit_minor,
			built_through_journal_id=excluded.built_through_journal_id
		WHERE t.built_through_journal_id < excluded.built_through_journal_id
	)
	SELECT coalesce(max(id)::text, '') FROM page`, run.Checkpoint, run.Kind, run.ID, limit).Scan(&key)
	return key, err
}

// PeriodTotal is movement on one chart account for a posting month and tax type.
type PeriodTotal struct {
	DebitMinor, CreditMinor, BuiltThroughJournalID int64
}

const ledgerTree = `WITH RECURSIVE tree AS (
		SELECT code FROM ledger_account WHERE code=$1
		UNION
		SELECT a.code FROM ledger_account a JOIN tree t ON a.parent=t.code
	)`

// ReadPeriodTotal sums descendants at read time, including retired leaves.
func ReadPeriodTotal(ctx context.Context, db store.DBTX, period, code, taxType string) (PeriodTotal, error) {
	var total PeriodTotal
	err := db.QueryRow(ctx, ledgerTree+`
	SELECT coalesce(sum(debit_minor),0), coalesce(sum(credit_minor),0), coalesce(max(built_through_journal_id),0)
	FROM period_total JOIN tree ON ledger_account=tree.code WHERE period=$2 AND tax_type=$3`,
		code, period, taxType).Scan(&total.DebitMinor, &total.CreditMinor, &total.BuiltThroughJournalID)
	return total, err
}
