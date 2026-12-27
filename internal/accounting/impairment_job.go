package accounting

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/calc"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const impairmentReferencePrefix = "impairment/"

// RunImpairment catches up at startup, then wakes at each local month
// boundary to post the allowance change from the month-end snapshots.
func RunImpairment(ctx context.Context, db *Store, pack *countrypack.Pack, c clock.Clock, logger *slog.Logger) {
	for ctx.Err() == nil {
		next, err := BuildImpairment(ctx, db, pack, c)
		delay := next.Sub(c.Now())
		if err != nil {
			logger.ErrorContext(ctx, "accounting impairment failed", slog.Any("error", err))
			delay = time.Minute
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

// BuildImpairment runs the latest month-end snapshot's allowance when no run
// has finished it yet and returns the next local month boundary.
func BuildImpairment(ctx context.Context, db *Store, pack *countrypack.Pack, c clock.Clock) (time.Time, error) {
	day, err := pack.LocalDay(c.Now())
	if err != nil {
		return time.Time{}, err
	}
	date, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return time.Time{}, err
	}
	firstOfNext := time.Date(date.Year(), date.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, 1, 0)
	next, _, err := pack.LocalDayBounds(firstOfNext.Format(time.DateOnly))
	if err != nil {
		return time.Time{}, err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	w, err := NewJobWorker(ctx, db, c)
	if err != nil {
		return time.Time{}, err
	}
	asOf, found, err := latestMonthEndSnapshot(ctx, w.db)
	if err != nil || !found {
		return next, err
	}
	finished, err := impairmentFinished(ctx, w.db, asOf)
	if err != nil || finished {
		return next, err
	}
	if _, err := w.ImpairmentFor(ctx, pack, asOf); err != nil {
		return time.Time{}, err
	}
	return next, nil
}

// ImpairmentFor resumes an unfinished impairment run or posts the allowance
// change for one month-end day. A finished run for the day is returned as is.
func (w *JobWorker) ImpairmentFor(ctx context.Context, pack *countrypack.Pack, asOf string) (JobRun, error) {
	run, err := scanJob(w.db.QueryRow(ctx, "SELECT "+jobColumns+
		" FROM accounting.job_run WHERE kind=$1 ORDER BY id DESC LIMIT 1", impairmentKind))
	if errors.Is(err, domain.ErrNotFound) || (err == nil && run.State == finished && run.AsOf != asOf) {
		run, err = w.Start(ctx, impairmentKind, asOf, pack.Edition)
	}
	if err != nil {
		return JobRun{}, err
	}
	if run.State != finished {
		service, err := impairmentService(pack)
		if err != nil {
			return JobRun{}, err
		}
		if err := w.Run(ctx, impairmentKind, run.ID, impairmentItem(pack, w.clock, service)); err != nil {
			return JobRun{}, err
		}
		run, err = loadJob(ctx, w.db, run.ID)
		if err != nil {
			return JobRun{}, err
		}
	}
	return run, nil
}

func impairmentItem(pack *countrypack.Pack, c clock.Clock, service *Service) JobItem {
	return func(ctx context.Context, tx pgx.Tx, run JobRun) (string, error) {
		if run.Checkpoint != "" {
			return "", nil
		}
		poster := journalPoster{service: service, pack: pack, clock: c}
		return impairmentMonth(ctx, tx, poster, run)
	}
}

func impairmentMonth(ctx context.Context, tx pgx.Tx, poster journalPoster, run JobRun) (string, error) {
	pack := poster.pack
	cutoff, err := monthEndSnapshotCutoff(ctx, tx, run.AsOf)
	if err != nil {
		return "", err
	}
	target, err := impairmentAllowanceFromSnapshots(ctx, tx, pack, run.AsOf, cutoff)
	if err != nil {
		return "", err
	}
	at := poster.clock.Now().UTC().Truncate(time.Microsecond)
	day, err := pack.LocalDay(at)
	if err != nil {
		return "", err
	}
	rule, err := pack.ResolvePostingRule(countrypack.PostingKey{Kind: impairmentKind}, day)
	if err != nil {
		return "", err
	}
	current, err := allowanceBalanceMinor(ctx, tx, rule.Credit)
	if err != nil {
		return "", err
	}
	if err := postImpairmentChange(ctx, tx, poster, run, target-current); err != nil {
		return "", err
	}
	return run.AsOf, nil
}

func postImpairmentChange(ctx context.Context, tx pgx.Tx, poster journalPoster, run JobRun, delta int64) error {
	if delta == 0 {
		return nil
	}
	kind, amount := impairmentKind, delta
	if delta < 0 {
		kind, amount = impairmentReversalKind, -delta
	}
	money, err := domain.NewMoney(poster.pack.Currency, poster.pack.FractionalDigits, amount)
	if err != nil {
		return err
	}
	post := &impairmentPosting{
		poster: poster, tx: tx, correlation: "impairment-" + run.AsOf,
		entry: postingEntry{
			MovementInstruction: MovementInstruction{Kind: kind, Source: accountingSource},
			BusinessReference:   impairmentReferencePrefix + run.AsOf,
			EffectiveOn:         run.AsOf,
			Parts:               []postingPart{{Amount: money}},
		},
	}
	return poster.service.DispatchMovement(ctx, MovementInstruction{Kind: kind, Source: accountingSource, impairment: post})
}

func latestMonthEndSnapshot(ctx context.Context, db *Store) (string, bool, error) {
	var asOf string
	err := db.QueryRow(ctx, `SELECT to_char(as_of, 'YYYY-MM-DD')
		FROM accounting.job_run
		WHERE kind=$1 AND state='finished' AND to_char(as_of + 1, 'DD')='01'
		ORDER BY as_of DESC, id DESC LIMIT 1`, accountSnapshotsKind).Scan(&asOf)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return asOf, true, nil
}

func impairmentFinished(ctx context.Context, db *Store, asOf string) (bool, error) {
	var finished bool
	err := db.QueryRow(ctx, `SELECT EXISTS (
		SELECT FROM accounting.job_run
		WHERE kind=$1 AND state='finished' AND as_of=$2::date)`, impairmentKind, asOf).Scan(&finished)
	return finished, err
}

func monthEndSnapshotCutoff(ctx context.Context, tx pgx.Tx, asOf string) (time.Time, error) {
	var cutoff time.Time
	err := tx.QueryRow(ctx, `SELECT cutoff FROM accounting.job_run
		WHERE kind=$1 AND state='finished' AND as_of=$2::date
		ORDER BY id DESC LIMIT 1`, accountSnapshotsKind, asOf).Scan(&cutoff)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, fmt.Errorf("impairment: month-end snapshot for %s: %w", asOf, domain.ErrNotFound)
	}
	if err != nil {
		return time.Time{}, err
	}
	return cutoff.UTC().Truncate(time.Microsecond), nil
}

type monthEndSnapshotAccount struct {
	reference string
	arrears   int64
}

func monthEndSnapshotAccounts(ctx context.Context, tx pgx.Tx, cutoff time.Time) ([]monthEndSnapshotAccount, error) {
	rows, err := tx.Query(ctx, `SELECT a.account_reference, s.collectable_arrears_minor
		FROM accounting.account_snapshot s
		JOIN accounting.taxpayer_account a ON a.id = s.account_id
		WHERE s.cutoff = $1
		ORDER BY a.id`, cutoff)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (monthEndSnapshotAccount, error) {
		var a monthEndSnapshotAccount
		err := row.Scan(&a.reference, &a.arrears)
		return a, err
	})
}

func collectableArrearsByAge(ctx context.Context, tx pgx.Tx, account, cutoffDay, asOf string,
	cutoff time.Time) ([]agedArrears, error) {
	groups, err := balanceMovements(ctx, tx, account, cutoff, cutoffDay)
	if err != nil {
		return nil, err
	}
	type periodKey struct{ start, end string }
	balance := make(map[periodKey]int64)
	oldestDue := make(map[periodKey]string)
	for _, group := range groups {
		if group.period == (calc.Period{}) {
			continue
		}
		key := periodKey{group.period.Start, group.period.End}
		balance[key] += group.debit - group.credit
		if group.due != "" && (oldestDue[key] == "" || group.due < oldestDue[key]) {
			oldestDue[key] = group.due
		}
	}
	aged := make([]agedArrears, 0, len(balance))
	for key, minor := range balance {
		if minor <= 0 {
			continue
		}
		dated := oldestDue[key]
		if dated == "" {
			dated = key.end
		}
		age, err := impairmentAgeDays(asOf, dated)
		if err != nil {
			return nil, err
		}
		aged = append(aged, agedArrears{AgeDays: age, Minor: minor})
	}
	return aged, nil
}

func impairmentAllowanceFromSnapshots(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack,
	asOf string, cutoff time.Time) (int64, error) {
	bands := pack.Accounting.Impairment.AgeBands
	if len(bands) == 0 {
		return 0, countrypack.ErrMissingPolicy
	}
	accounts, err := monthEndSnapshotAccounts(ctx, tx, cutoff)
	if err != nil {
		return 0, err
	}
	day := countrypack.StatutoryDay(pack, cutoff)
	totals := make([]int64, len(bands))
	for _, account := range accounts {
		aged, err := collectableArrearsByAge(ctx, tx, account.reference, day, asOf, cutoff)
		if err != nil {
			return 0, err
		}
		var sum int64
		for _, item := range aged {
			sum += item.Minor
		}
		if sum != account.arrears {
			return 0, fmt.Errorf("impairment: snapshot arrears %d for %s do not match journal %d",
				account.arrears, account.reference, sum)
		}
		for _, item := range aged {
			index, err := impairmentBandIndex(bands, item.AgeDays)
			if err != nil {
				return 0, err
			}
			totals[index] += item.Minor
		}
	}
	return impairmentAllowanceMinor(pack, totals)
}

func allowanceBalanceMinor(ctx context.Context, tx pgx.Tx, allowanceAccount string) (int64, error) {
	var minor int64
	err := tx.QueryRow(ctx, `SELECT
		coalesce(sum(amount_minor) FILTER (WHERE side='credit'), 0)::bigint -
		coalesce(sum(amount_minor) FILTER (WHERE side='debit'), 0)::bigint
		FROM accounting.ledger_line WHERE ledger_account=$1`, allowanceAccount).Scan(&minor)
	return minor, err
}
