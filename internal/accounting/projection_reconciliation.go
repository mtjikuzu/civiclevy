package accounting

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	projectionReconciliationKind = "projection_reconciliation"
	liabilityBalanceStream       = "liability_balance"
	creditBalanceStream          = "credit_balance"
	differenceOpen               = "open"
)

// ProjectionReconciliation rebuilds the liability and credit projections from
// posted lines without changing them, recording any difference it finds.
type ProjectionReconciliation struct {
	Store *Store
	Pack  *countrypack.Pack
	Clock clock.Clock
}

// Name identifies the job in the daily scheduler and the Accounting job history.
func (ProjectionReconciliation) Name() string { return projectionReconciliationKind }

// RunDaily resumes a stopped run before starting one for the pack-local day.
func (p ProjectionReconciliation) RunDaily(ctx context.Context, _ string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	day, err := p.Pack.LocalDay(p.Clock.Now())
	if err != nil {
		return err
	}
	w, err := NewJobWorker(ctx, p.Store, p.Clock)
	if err != nil {
		return err
	}
	run, err := scanJob(w.db.QueryRow(ctx, "SELECT "+jobColumns+
		" FROM accounting.job_run WHERE kind=$1 ORDER BY id DESC LIMIT 1", p.Name()))
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return err
	}
	if run.ID != 0 && run.State != finished {
		if err := w.Run(ctx, p.Name(), run.ID, p.item()); err != nil {
			return err
		}
		if run.AsOf == day {
			return nil
		}
	}
	run, err = w.Start(ctx, p.Name(), day, p.Pack.Edition)
	if err != nil {
		return err
	}
	return w.Run(ctx, p.Name(), run.ID, p.item())
}

func (p ProjectionReconciliation) item() JobItem {
	return func(ctx context.Context, tx pgx.Tx, run JobRun) (string, error) {
		if _, err := tx.Exec(ctx, balanceIsolation); err != nil {
			return "", err
		}
		after, err := reconciliationCheckpoint(run.Checkpoint)
		if err != nil {
			return "", err
		}
		window, err := readReconciliationWindow(ctx, tx, run)
		if err != nil {
			return "", err
		}
		account, found, err := nextReconciliationAccount(ctx, tx, window, after)
		if err != nil || !found {
			return "", err
		}
		if err := recordProjectionDifferences(ctx, tx, run.ID, account); err != nil {
			return "", err
		}
		return strconv.FormatInt(account, 10), nil
	}
}

type reconciliationWindow struct {
	all       bool
	watermark time.Time
}

// A Sunday run checks every account. Any other day checks accounts changed
// since the last finished run, or every account when no run has finished.
func readReconciliationWindow(ctx context.Context, tx pgx.Tx, run JobRun) (reconciliationWindow, error) {
	date, err := time.Parse(time.DateOnly, run.AsOf)
	if err != nil {
		return reconciliationWindow{}, err
	}
	if date.Weekday() == time.Sunday {
		return reconciliationWindow{all: true}, nil
	}
	var cutoff time.Time
	err = tx.QueryRow(ctx, `SELECT cutoff FROM accounting.job_run
		WHERE kind=$1 AND state='finished' AND id<$2 ORDER BY id DESC LIMIT 1`,
		run.Kind, run.ID).Scan(&cutoff)
	if errors.Is(err, pgx.ErrNoRows) {
		return reconciliationWindow{all: true}, nil
	}
	if err != nil {
		return reconciliationWindow{}, err
	}
	return reconciliationWindow{watermark: cutoff}, nil
}

func reconciliationCheckpoint(checkpoint string) (int64, error) {
	if checkpoint == "" {
		return 0, nil
	}
	after, err := strconv.ParseInt(checkpoint, 10, 64)
	if err != nil || after < 0 {
		return 0, domain.ErrInvalid
	}
	return after, nil
}

func nextReconciliationAccount(ctx context.Context, tx pgx.Tx, window reconciliationWindow, after int64) (int64, bool, error) {
	if window.all {
		return scanReconciliationAccount(tx.QueryRow(ctx,
			`SELECT id FROM accounting.taxpayer_account WHERE id>$1 ORDER BY id LIMIT 1`, after))
	}
	return scanReconciliationAccount(tx.QueryRow(ctx, `SELECT a.id FROM accounting.taxpayer_account a
		WHERE a.id>$2 AND EXISTS (
			SELECT FROM accounting.ledger_line l
			JOIN accounting.ledger_entry e ON e.id=l.entry_id
			JOIN accounting.ledger_journal j ON j.id=e.journal_id
			WHERE l.account_id=a.id AND j.recorded_at>=$1)
		ORDER BY a.id LIMIT 1`, window.watermark, after))
}

func scanReconciliationAccount(row pgx.Row) (int64, bool, error) {
	var id int64
	err := row.Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	return id, err == nil, err
}

func recordProjectionDifferences(ctx context.Context, tx pgx.Tx, runID, accountID int64) error {
	if err := recordLiabilityDifferences(ctx, tx, runID, accountID); err != nil {
		return err
	}
	return recordCreditDifferences(ctx, tx, runID, accountID)
}

type liabilityProjectionRow struct {
	reference, component                                   string
	expectedDebit, expectedCredit, foundDebit, foundCredit int64
}

func recordLiabilityDifferences(ctx context.Context, tx pgx.Tx, runID, accountID int64) error {
	rows, err := tx.Query(ctx, `WITH expected AS (
			SELECT l.liability_id, l.component,
				coalesce(sum(l.amount_minor) FILTER (WHERE l.side='debit'),0)::bigint AS debit,
				coalesce(sum(l.amount_minor) FILTER (WHERE l.side='credit'),0)::bigint AS credit
			FROM accounting.ledger_line l
			JOIN accounting.liability d ON d.id=l.liability_id
			WHERE l.liability_id IS NOT NULL AND d.account_id=$1
			GROUP BY l.liability_id, l.component
		), found AS (
			SELECT b.liability_id, b.component, b.debit_minor AS debit, b.credit_minor AS credit
			FROM accounting.liability_balance b
			JOIN accounting.liability d ON d.id=b.liability_id
			WHERE d.account_id=$1
		)
		SELECT d.liability_reference, coalesce(e.component,f.component),
			coalesce(e.debit,0), coalesce(e.credit,0), coalesce(f.debit,0), coalesce(f.credit,0)
		FROM expected e
		FULL OUTER JOIN found f ON e.liability_id=f.liability_id AND e.component=f.component
		JOIN accounting.liability d ON d.id=coalesce(e.liability_id,f.liability_id)
		WHERE coalesce(e.debit,0)<>coalesce(f.debit,0) OR coalesce(e.credit,0)<>coalesce(f.credit,0)
		ORDER BY d.id, coalesce(e.component,f.component)`, accountID)
	if err != nil {
		return err
	}
	records, err := collectProjectionRows(rows, func(row pgx.CollectableRow, r *liabilityProjectionRow) error {
		return row.Scan(&r.reference, &r.component, &r.expectedDebit, &r.expectedCredit,
			&r.foundDebit, &r.foundCredit)
	})
	if err != nil {
		return err
	}
	for _, r := range records {
		target := differenceTarget{runID: runID, accountID: accountID,
			stream: liabilityBalanceStream, subject: r.reference + "/" + r.component}
		err := recordSubjectSides(ctx, tx, target,
			projectionSide{expected: r.expectedDebit, found: r.foundDebit},
			projectionSide{expected: r.expectedCredit, found: r.foundCredit})
		if err != nil {
			return err
		}
	}
	return nil
}

type creditProjectionRow struct {
	reference                                              string
	expectedDebit, expectedCredit, foundDebit, foundCredit int64
}

func recordCreditDifferences(ctx context.Context, tx pgx.Tx, runID, accountID int64) error {
	rows, err := tx.Query(ctx, `WITH expected AS (
			SELECT l.credit_id,
				coalesce(sum(l.amount_minor) FILTER (WHERE l.side='debit'),0)::bigint AS debit,
				coalesce(sum(l.amount_minor) FILTER (WHERE l.side='credit'),0)::bigint AS credit
			FROM accounting.ledger_line l
			JOIN accounting.credit c ON c.id=l.credit_id
			WHERE l.credit_id IS NOT NULL AND c.account_id=$1
			GROUP BY l.credit_id
		), found AS (
			SELECT b.credit_id, b.spent_minor AS debit, b.granted_minor AS credit
			FROM accounting.credit_balance b
			JOIN accounting.credit c ON c.id=b.credit_id
			WHERE c.account_id=$1
		)
		SELECT c.credit_reference,
			coalesce(e.debit,0), coalesce(e.credit,0), coalesce(f.debit,0), coalesce(f.credit,0)
		FROM expected e
		FULL OUTER JOIN found f ON e.credit_id=f.credit_id
		JOIN accounting.credit c ON c.id=coalesce(e.credit_id,f.credit_id)
		WHERE coalesce(e.debit,0)<>coalesce(f.debit,0) OR coalesce(e.credit,0)<>coalesce(f.credit,0)
		ORDER BY c.id`, accountID)
	if err != nil {
		return err
	}
	records, err := collectProjectionRows(rows, func(row pgx.CollectableRow, r *creditProjectionRow) error {
		return row.Scan(&r.reference, &r.expectedDebit, &r.expectedCredit, &r.foundDebit, &r.foundCredit)
	})
	if err != nil {
		return err
	}
	for _, r := range records {
		target := differenceTarget{runID: runID, accountID: accountID,
			stream: creditBalanceStream, subject: r.reference}
		err := recordSubjectSides(ctx, tx, target,
			projectionSide{expected: r.expectedDebit, found: r.foundDebit},
			projectionSide{expected: r.expectedCredit, found: r.foundCredit})
		if err != nil {
			return err
		}
	}
	return nil
}

func collectProjectionRows[T any](rows pgx.Rows, scan func(pgx.CollectableRow, *T) error) ([]T, error) {
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (T, error) {
		var record T
		err := scan(row, &record)
		return record, err
	})
}

type differenceTarget struct {
	runID, accountID int64
	stream, subject  string
}

type projectionSide struct {
	expected, found int64
}

func recordSubjectSides(ctx context.Context, tx pgx.Tx, target differenceTarget,
	debit, credit projectionSide,
) error {
	err := recordDifferenceSide(ctx, tx, target, debitSide, debit)
	if err != nil {
		return err
	}
	return recordDifferenceSide(ctx, tx, target, creditSide, credit)
}

func recordDifferenceSide(ctx context.Context, tx pgx.Tx, target differenceTarget,
	side string, figure projectionSide,
) error {
	if figure.expected == figure.found {
		return nil
	}
	_, err := tx.Exec(ctx, `INSERT INTO accounting.reconciliation_difference
		(run_id,stream,subject,side,account_id,expected_minor,found_minor)
		VALUES ($1,$2,$3,$4,$5,$6,$7)`, target.runID, target.stream, target.subject, side,
		target.accountID, figure.expected, figure.found)
	return err
}
