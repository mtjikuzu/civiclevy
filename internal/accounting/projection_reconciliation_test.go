package accounting

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func runProjectionReconciliation(t *testing.T, f postingFixture) JobRun {
	t.Helper()
	job := ProjectionReconciliation{Store: f.store, Pack: f.pack, Clock: f.clock}
	if err := job.RunDaily(t.Context(), "test"); err != nil {
		t.Fatal(err)
	}
	var id int64
	err := f.store.QueryRow(t.Context(), `SELECT id FROM accounting.job_run WHERE kind=$1 ORDER BY id DESC LIMIT 1`,
		projectionReconciliationKind).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	run, err := loadJob(t.Context(), f.store, id)
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func differenceCount(t *testing.T, st *Store, runID int64) int {
	t.Helper()
	var count int
	if err := st.QueryRow(t.Context(), `SELECT count(*) FROM accounting.reconciliation_difference WHERE run_id=$1`,
		runID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

type storedDifference struct {
	ID                                   int64
	Stream, Subject, Side, State         string
	AccountID, ExpectedMinor, FoundMinor int64
}

func readDifferenceRows(t *testing.T, st *Store, runID int64) []storedDifference {
	t.Helper()
	rows, err := st.Query(t.Context(), `SELECT id,stream,subject,side,state,coalesce(account_id,0),expected_minor,found_minor
		FROM accounting.reconciliation_difference WHERE run_id=$1 ORDER BY id`, runID)
	if err != nil {
		t.Fatal(err)
	}
	records, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (storedDifference, error) {
		var d storedDifference
		err := row.Scan(&d.ID, &d.Stream, &d.Subject, &d.Side, &d.State, &d.AccountID,
			&d.ExpectedMinor, &d.FoundMinor)
		return d, err
	})
	if err != nil {
		t.Fatal(err)
	}
	return records
}

func TestProjectionReconciliationRecordsNothingWhenProjectionsMatch(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	f.clock = clock.NewFixedClock(time.Date(2026, 1, 14, 12, 0, 0, 0, time.UTC))
	if _, err := f.post(ctx, f.entry("assessed"), f.payment()); err != nil {
		t.Fatal(err)
	}
	run := runProjectionReconciliation(t, f)
	if run.Kind != projectionReconciliationKind || run.State != finished || run.Processed != 1 ||
		run.AsOf != "2026-01-14" || run.Checkpoint != strconv.FormatInt(f.account.ID, 10) {
		t.Fatalf("run = %+v", run)
	}
	if count := differenceCount(t, f.store, run.ID); count != 0 {
		t.Fatalf("differences = %d, want none", count)
	}
}

func TestProjectionReconciliationRecordsAlteredLiabilityAndMarksBalanceIncomplete(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	f.clock = clock.NewFixedClock(time.Date(2026, 1, 14, 12, 0, 0, 0, time.UTC))
	if _, err := f.post(ctx, f.entry("assessed"), f.payment()); err != nil {
		t.Fatal(err)
	}
	f.balanceFixtureSQL(t, `UPDATE accounting.liability_balance
		SET debit_minor=debit_minor+100 WHERE liability_id=42 AND component='TAXLB'`)
	run := runProjectionReconciliation(t, f)
	differences := readDifferenceRows(t, f.store, run.ID)
	if len(differences) != 1 {
		t.Fatalf("differences = %+v, want one", differences)
	}
	d := differences[0]
	if d.Stream != liabilityBalanceStream || d.Subject != "LIAB-42/TAXLB" || d.Side != debitSide ||
		d.ExpectedMinor != 1234 || d.FoundMinor != 1334 || d.State != differenceOpen || d.AccountID != f.account.ID {
		t.Fatalf("difference = %+v", d)
	}
	var stored int64
	err := f.store.QueryRow(ctx, `SELECT debit_minor FROM accounting.liability_balance
		WHERE liability_id=42 AND component='TAXLB'`).Scan(&stored)
	if err != nil || stored != 1334 {
		t.Fatalf("stored projection = %d, %v; the job must change nothing", stored, err)
	}
	query := BalanceQuery{Store: f.store, Pack: f.pack}
	cutoff := f.clock.Now()
	if _, err := query.Balance(ctx, snapshotKey(f), cutoff); !errors.Is(err, ErrBalanceIncomplete) {
		t.Fatalf("balance with open difference = %v, want balance_incomplete", err)
	}
	if _, err := f.store.Exec(ctx, `INSERT INTO registration_view VALUES ('reg-1','vat','tp-1','A','active','active',1)`); err != nil {
		t.Fatal(err)
	}
	handler := NewAccountHandler(f.store, f.pack, f.clock, nil, projectedOffice)
	var problem struct {
		Errors []struct {
			Reason string `json:"reason"`
		} `json:"errors"`
	}
	getLedgerResource(t, handler, accountOfficer(), balanceURL, 503, &problem)
	if len(problem.Errors) != 1 || problem.Errors[0].Reason != "balance_incomplete" {
		t.Fatalf("incomplete balance problem = %+v", problem)
	}
	f.balanceFixtureSQL(t, `UPDATE accounting.reconciliation_difference SET state='explained'`)
	if _, err := query.Balance(ctx, snapshotKey(f), cutoff); err != nil {
		t.Fatalf("balance after explaining the difference = %v", err)
	}
}

func TestProjectionReconciliationRecordsAlteredCredit(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	f.clock = clock.NewFixedClock(time.Date(2026, 1, 14, 12, 0, 0, 0, time.UTC))
	if _, err := f.post(ctx, f.entry("assessed"), f.payment()); err != nil {
		t.Fatal(err)
	}
	f.balanceFixtureSQL(t, `UPDATE accounting.credit_balance
		SET granted_minor=granted_minor+100 WHERE credit_id=7`)
	run := runProjectionReconciliation(t, f)
	differences := readDifferenceRows(t, f.store, run.ID)
	if len(differences) != 1 {
		t.Fatalf("differences = %+v, want one", differences)
	}
	d := differences[0]
	if d.Stream != creditBalanceStream || d.Subject != "CR-7" || d.Side != creditSide ||
		d.ExpectedMinor != 1234 || d.FoundMinor != 1334 || d.State != differenceOpen || d.AccountID != f.account.ID {
		t.Fatalf("difference = %+v", d)
	}
}

func TestProjectionReconciliationChecksChangedAccountsDailyAndAllWeekly(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	postedAt := time.Date(2026, 1, 14, 12, 0, 0, 0, time.UTC)
	f.clock = clock.NewFixedClock(postedAt)
	if _, err := f.post(ctx, f.entry("assessed"), f.payment()); err != nil {
		t.Fatal(err)
	}
	if f.openSecondAccount(t) == 0 {
		t.Fatal("missing second account")
	}
	f.clock = clock.NewFixedClock(postedAt.Add(time.Hour))
	first := runProjectionReconciliation(t, f)
	if first.AsOf != "2026-01-14" || first.Processed != 2 || differenceCount(t, f.store, first.ID) != 0 {
		t.Fatalf("first run = %+v", first)
	}
	f.balanceFixtureSQL(t, `UPDATE accounting.liability_balance
		SET debit_minor=debit_minor+100 WHERE liability_id=42;
		INSERT INTO accounting.liability_balance (liability_id,component,debit_minor,credit_minor)
		VALUES (43,'TAXLB',500,0)`)
	f.clock = clock.NewFixedClock(time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC))
	daily := runProjectionReconciliation(t, f)
	if daily.AsOf != "2026-01-15" || daily.Processed != 0 || differenceCount(t, f.store, daily.ID) != 0 {
		t.Fatalf("daily run = %+v", daily)
	}
	f.clock = clock.NewFixedClock(time.Date(2026, 1, 18, 12, 0, 0, 0, time.UTC))
	weekly := runProjectionReconciliation(t, f)
	if weekly.AsOf != "2026-01-18" || weekly.Processed != 2 || differenceCount(t, f.store, weekly.ID) != 2 {
		t.Fatalf("weekly run = %+v", weekly)
	}
}

func TestProjectionReconciliationResumesAfterCheckpoint(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	at := time.Date(2026, 1, 14, 12, 0, 0, 0, time.UTC)
	f.clock = clock.NewFixedClock(at)
	if _, err := f.post(ctx, f.entry("assessed"), f.payment()); err != nil {
		t.Fatal(err)
	}
	if f.openSecondAccount(t) == 0 {
		t.Fatal("missing second account")
	}
	f.balanceFixtureSQL(t, `UPDATE accounting.liability_balance
		SET debit_minor=debit_minor+100 WHERE liability_id=42;
		INSERT INTO accounting.liability_balance (liability_id,component,debit_minor,credit_minor)
		VALUES (43,'TAXLB',500,0)`)
	w := jobWorker(t, f.store, at)
	run, err := w.Start(ctx, projectionReconciliationKind, "2026-01-14", f.pack.Edition)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Exec(ctx, `UPDATE accounting.job_run
		SET processed=1, checkpoint=$2, revision=revision+1 WHERE id=$1`,
		run.ID, strconv.FormatInt(f.account.ID, 10)); err != nil {
		t.Fatal(err)
	}
	job := ProjectionReconciliation{Store: f.store, Pack: f.pack, Clock: f.clock}
	if err := w.Run(ctx, projectionReconciliationKind, run.ID, job.item()); err != nil {
		t.Fatal(err)
	}
	differences := readDifferenceRows(t, f.store, run.ID)
	if len(differences) != 1 || differences[0].Subject != "LIAB-43/TAXLB" ||
		differences[0].ExpectedMinor != 0 || differences[0].FoundMinor != 500 {
		t.Fatalf("resumed differences = %+v", differences)
	}
	loaded, err := loadJob(ctx, f.store, run.ID)
	if err != nil || loaded.State != finished || loaded.Processed != 2 {
		t.Fatalf("resumed run = %+v, %v", loaded, err)
	}
}

func TestProjectionReconciliationRunDailyResumesAndStartsNextDay(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	day1 := time.Date(2026, 1, 14, 12, 0, 0, 0, time.UTC)
	f.clock = clock.NewFixedClock(day1)
	w := jobWorker(t, f.store, day1)
	started, err := w.Start(ctx, projectionReconciliationKind, "2026-01-14", f.pack.Edition)
	if err != nil {
		t.Fatal(err)
	}
	job := ProjectionReconciliation{Store: f.store, Pack: f.pack, Clock: f.clock}
	if err := job.RunDaily(ctx, "resume"); err != nil {
		t.Fatal(err)
	}
	var runs int
	var firstState string
	err = f.store.QueryRow(ctx, `SELECT count(*), min(state) FROM accounting.job_run WHERE kind=$1`,
		projectionReconciliationKind).Scan(&runs, &firstState)
	if err != nil || runs != 1 || firstState != finished {
		t.Fatalf("same-day resume = %d runs, state %q, %v", runs, firstState, err)
	}
	loaded, err := loadJob(ctx, f.store, started.ID)
	if err != nil || loaded.State != finished {
		t.Fatalf("resumed run = %+v, %v", loaded, err)
	}
	f.clock = clock.NewFixedClock(time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC))
	job.Clock = f.clock
	if err := job.RunDaily(ctx, "next-day"); err != nil {
		t.Fatal(err)
	}
	if err := f.store.QueryRow(ctx, `SELECT count(*) FROM accounting.job_run WHERE kind=$1`,
		projectionReconciliationKind).Scan(&runs); err != nil || runs != 2 {
		t.Fatalf("next-day runs = %d, %v", runs, err)
	}
	latest := latestProjectionRun(t, f.store)
	if latest.AsOf != "2026-01-15" || latest.State != finished {
		t.Fatalf("latest run = %+v", latest)
	}
}

func TestProjectionReconciliationCheckpointParsing(t *testing.T) {
	t.Parallel()
	if got, err := reconciliationCheckpoint(""); err != nil || got != 0 {
		t.Fatalf("empty checkpoint = %d, %v", got, err)
	}
	if got, err := reconciliationCheckpoint("42"); err != nil || got != 42 {
		t.Fatalf("numeric checkpoint = %d, %v", got, err)
	}
	for _, invalid := range []string{"x", "-1"} {
		if _, err := reconciliationCheckpoint(invalid); !errors.Is(err, domain.ErrInvalid) {
			t.Fatalf("invalid checkpoint %q = %v", invalid, err)
		}
	}
}

func TestProjectionReconciliationHelpersValidateInput(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	err := f.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := readReconciliationWindow(ctx, tx, JobRun{
			AsOf: "bad", Kind: projectionReconciliationKind, ID: 1,
		}); err == nil {
			return errors.New("invalid as-of day accepted")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	job := ProjectionReconciliation{Store: f.store, Pack: f.pack, Clock: f.clock}
	for _, run := range []JobRun{
		{AsOf: "2026-01-14", Kind: projectionReconciliationKind, Checkpoint: "bad"},
		{AsOf: "bad", Kind: projectionReconciliationKind},
	} {
		err = f.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			_, err := job.item()(ctx, tx, run)
			return err
		})
		if err == nil {
			t.Fatalf("item accepted %+v", run)
		}
	}
	broken := *f.pack
	broken.Timezone = "Bad/Zone"
	job.Pack = &broken
	if err := job.RunDaily(ctx, "bad-zone"); err == nil {
		t.Fatal("invalid pack timezone accepted")
	}
	job.Pack = f.pack
	w := jobWorker(t, f.store, f.clock.Now())
	started, err := w.Start(ctx, projectionReconciliationKind, "2026-01-14", f.pack.Edition)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Exec(ctx, `UPDATE accounting.job_run
		SET processed=1, checkpoint='bad', revision=revision+1 WHERE id=$1`, started.ID); err != nil {
		t.Fatal(err)
	}
	if err := job.RunDaily(ctx, "bad-checkpoint"); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("resume with invalid checkpoint = %v", err)
	}
}

func TestProjectionReconciliationStopsOnConflictingDifference(t *testing.T) {
	t.Parallel()
	t.Run("liability", func(t *testing.T) {
		t.Parallel()
		f := newPostingFixture(t)
		ctx := t.Context()
		f.clock = clock.NewFixedClock(time.Date(2026, 1, 14, 12, 0, 0, 0, time.UTC))
		if _, err := f.post(ctx, f.entry("assessed"), f.payment()); err != nil {
			t.Fatal(err)
		}
		w := jobWorker(t, f.store, f.clock.Now())
		run, err := w.Start(ctx, projectionReconciliationKind, "2026-01-14", f.pack.Edition)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.Exec(ctx, `INSERT INTO accounting.reconciliation_difference
			(run_id,stream,subject,side,account_id,expected_minor,found_minor)
			VALUES ($1,$2,'LIAB-42/TAXLB',$3,$4,1,2)`,
			run.ID, liabilityBalanceStream, debitSide, f.account.ID); err != nil {
			t.Fatal(err)
		}
		f.balanceFixtureSQL(t, `UPDATE accounting.liability_balance
			SET debit_minor=debit_minor+100 WHERE liability_id=42 AND component='TAXLB'`)
		job := ProjectionReconciliation{Store: f.store, Pack: f.pack, Clock: f.clock}
		err = f.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			_, err := job.item()(ctx, tx, JobRun{ID: run.ID, AsOf: "2026-01-14", Kind: projectionReconciliationKind})
			return err
		})
		if err == nil {
			t.Fatal("duplicate liability difference was accepted")
		}
	})
	t.Run("credit", func(t *testing.T) {
		t.Parallel()
		f := newPostingFixture(t)
		ctx := t.Context()
		f.clock = clock.NewFixedClock(time.Date(2026, 1, 14, 12, 0, 0, 0, time.UTC))
		if _, err := f.post(ctx, f.entry("assessed"), f.payment()); err != nil {
			t.Fatal(err)
		}
		w := jobWorker(t, f.store, f.clock.Now())
		run, err := w.Start(ctx, projectionReconciliationKind, "2026-01-14", f.pack.Edition)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.Exec(ctx, `INSERT INTO accounting.reconciliation_difference
			(run_id,stream,subject,side,account_id,expected_minor,found_minor)
			VALUES ($1,$2,'CR-7',$3,$4,1,2)`,
			run.ID, creditBalanceStream, creditSide, f.account.ID); err != nil {
			t.Fatal(err)
		}
		f.balanceFixtureSQL(t, `UPDATE accounting.credit_balance
			SET granted_minor=granted_minor+100 WHERE credit_id=7`)
		job := ProjectionReconciliation{Store: f.store, Pack: f.pack, Clock: f.clock}
		err = f.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			_, err := job.item()(ctx, tx, JobRun{ID: run.ID, AsOf: "2026-01-14", Kind: projectionReconciliationKind})
			return err
		})
		if err == nil {
			t.Fatal("duplicate credit difference was accepted")
		}
	})
}

func latestProjectionRun(t *testing.T, st *Store) JobRun {
	t.Helper()
	var id int64
	err := st.QueryRow(t.Context(), `SELECT id FROM accounting.job_run WHERE kind=$1 ORDER BY id DESC LIMIT 1`,
		projectionReconciliationKind).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	run, err := loadJob(t.Context(), st, id)
	if err != nil {
		t.Fatal(err)
	}
	return run
}
