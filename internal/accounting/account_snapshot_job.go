package accounting

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const accountSnapshotsKind = "account_snapshots"

// RunAccountSnapshots catches up at startup, then wakes at each local day
// boundary to snapshot the day that ended and every account at month end.
func RunAccountSnapshots(ctx context.Context, db *Store, pack *countrypack.Pack, c clock.Clock, logger *slog.Logger) {
	for ctx.Err() == nil {
		next, err := BuildAccountSnapshots(ctx, db, pack, c)
		delay := next.Sub(c.Now())
		if err != nil {
			logger.ErrorContext(ctx, "accounting account snapshot failed", slog.Any("error", err))
			delay = time.Minute
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

// BuildAccountSnapshots runs the most recently ended local day and returns
// the next boundary that needs work so a restart never shifts the schedule.
func BuildAccountSnapshots(ctx context.Context, db *Store, pack *countrypack.Pack, c clock.Clock) (time.Time, error) {
	now := c.Now()
	day, err := pack.LocalDay(now)
	if err != nil {
		return time.Time{}, err
	}
	date, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return time.Time{}, err
	}
	ended := date.AddDate(0, 0, -1).Format(time.DateOnly)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	w, err := NewJobWorker(ctx, db, c)
	if err != nil {
		return time.Time{}, err
	}
	if _, err := w.SnapshotAccounts(ctx, pack, ended); err != nil {
		return time.Time{}, err
	}
	next, _, err := pack.LocalDayBounds(date.AddDate(0, 0, 1).Format(time.DateOnly))
	return next, err
}

// SnapshotAccounts resumes an unfinished snapshot run or builds the run for
// one statutory local day. Its cutoff is the run's frozen instant.
func (w *JobWorker) SnapshotAccounts(ctx context.Context, pack *countrypack.Pack, asOf string) (JobRun, error) {
	run, err := scanJob(w.db.QueryRow(ctx, "SELECT "+jobColumns+
		" FROM accounting.job_run WHERE kind=$1 ORDER BY id DESC LIMIT 1", accountSnapshotsKind))
	if errors.Is(err, domain.ErrNotFound) || (err == nil && run.State == finished && run.AsOf != asOf) {
		run, err = w.Start(ctx, accountSnapshotsKind, asOf, pack.Edition)
	}
	if err != nil {
		return JobRun{}, err
	}
	if run.State != finished {
		err = w.Run(ctx, accountSnapshotsKind, run.ID, accountSnapshotItem(pack))
		if err != nil {
			return JobRun{}, err
		}
		run, err = loadJob(ctx, w.db, run.ID)
		if err != nil {
			return JobRun{}, err
		}
	}
	return run, nil
}

func accountSnapshotItem(pack *countrypack.Pack) JobItem {
	return func(ctx context.Context, tx pgx.Tx, run JobRun) (string, error) {
		if _, err := tx.Exec(ctx, balanceIsolation); err != nil {
			return "", err
		}
		return snapshotItem(ctx, tx, pack, run)
	}
}

func snapshotItem(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack, run JobRun) (string, error) {
	asOf, err := time.Parse(time.DateOnly, run.AsOf)
	if err != nil {
		return "", err
	}
	cutoff := run.Cutoff.UTC().Truncate(time.Microsecond)
	state, err := readBalanceSources(ctx, tx)
	if err != nil {
		return "", err
	}
	after, err := snapshotCheckpoint(run.Checkpoint)
	if err != nil {
		return "", err
	}
	monthEnd := asOf.AddDate(0, 0, 1).Day() == 1
	account, found, err := nextSnapshotAccount(ctx, tx, pack, run.AsOf, cutoff, after, monthEnd)
	if err != nil || !found {
		return "", err
	}
	snapshot, err := computeAccountSnapshot(ctx, tx, pack, state, account, cutoff)
	if err != nil {
		return "", err
	}
	components, err := json.Marshal(snapshot.Components)
	if err != nil {
		return "", err
	}
	_, err = tx.Exec(ctx, `INSERT INTO account_snapshot
		(account_id,cutoff,revision,debit_minor,credit_minor,reserved_minor,available_minor,
		 collectable_arrears_minor,component_balances)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
		ON CONFLICT (account_id,cutoff) DO NOTHING`,
		snapshot.AccountID, snapshot.Cutoff, snapshot.Revision, snapshot.DebitMinor, snapshot.CreditMinor,
		snapshot.ReservedMinor, snapshot.AvailableMinor, snapshot.CollectableArrearsMinor, components)
	if err != nil {
		return "", err
	}
	return strconv.FormatInt(snapshot.AccountID, 10), nil
}

func snapshotCheckpoint(checkpoint string) (int64, error) {
	if checkpoint == "" {
		return 0, nil
	}
	after, err := strconv.ParseInt(checkpoint, 10, 64)
	if err != nil || after < 0 {
		return 0, domain.ErrInvalid
	}
	return after, nil
}

func nextSnapshotAccount(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack,
	asOf string, cutoff time.Time, after int64, monthEnd bool) (snapshotAccount, bool, error) {
	if monthEnd {
		return scanSnapshotAccount(tx.QueryRow(ctx, `SELECT id,account_reference,registration_reference,tax_type,currency
			FROM taxpayer_account WHERE id>$1 ORDER BY id LIMIT 1`, after))
	}
	first, last, err := pack.LocalDayBounds(asOf)
	if err != nil {
		return snapshotAccount{}, false, err
	}
	end := last.Add(time.Nanosecond)
	return scanSnapshotAccount(tx.QueryRow(ctx, `SELECT a.id,a.account_reference,a.registration_reference,a.tax_type,a.currency
		FROM taxpayer_account a WHERE a.id>$4 AND (
			EXISTS (SELECT FROM ledger_line l JOIN ledger_entry e ON e.id=l.entry_id
				JOIN ledger_journal j ON j.id=e.journal_id
				WHERE l.account_id=a.id AND j.recorded_at>=$1 AND j.recorded_at<$2 AND j.recorded_at<=$3)
			OR EXISTS (SELECT FROM credit c JOIN credit_reservation r ON r.credit_id=c.id
				WHERE c.account_id=a.id AND (
					(r.reserved_at>=$1 AND r.reserved_at<$2 AND r.reserved_at<=$3)
					OR (r.ended_at IS NOT NULL AND r.ended_at>=$1 AND r.ended_at<$2 AND r.ended_at<=$3)))
		) ORDER BY a.id LIMIT 1`, first, end, cutoff, after))
}

func scanSnapshotAccount(row pgx.Row) (snapshotAccount, bool, error) {
	var a snapshotAccount
	err := row.Scan(&a.ID, &a.Reference, &a.Registration, &a.TaxType, &a.Currency)
	if errors.Is(err, pgx.ErrNoRows) {
		return snapshotAccount{}, false, nil
	}
	return a, err == nil, err
}
