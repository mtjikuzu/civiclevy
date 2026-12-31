package accounting

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

var (
	errInjected = errors.New("injected database failure")
	errRollback = errors.New("roll back the probe")
)

// failingTx fails its nth database call and passes every other one through.
type failingTx struct {
	pgx.Tx
	remaining int
}

func (f *failingTx) fail() error {
	f.remaining--
	if f.remaining == 0 {
		return errInjected
	}
	return nil
}

func (f *failingTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if err := f.fail(); err != nil {
		return pgconn.CommandTag{}, err
	}
	return f.Tx.Exec(ctx, sql, args...)
}

func (f *failingTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if err := f.fail(); err != nil {
		return nil, err
	}
	return f.Tx.Query(ctx, sql, args...)
}

func (f *failingTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if err := f.fail(); err != nil {
		return failedRow{err}
	}
	return f.Tx.QueryRow(ctx, sql, args...)
}

func (f *failingTx) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	if err := f.fail(); err != nil {
		return failedBatch{err: err}
	}
	return f.Tx.SendBatch(ctx, batch)
}

type failedRow struct{ err error }

func (r failedRow) Scan(...any) error { return r.err }

type failedBatch struct {
	pgx.BatchResults
	err error
}

func (b failedBatch) Close() error { return b.err }

// failEachCall runs the probe once for every database call it makes, failing
// that call, and requires each run to report the failure. It stops when a run
// makes fewer calls than the failure point, which means every call was tried.
func failEachCall(t *testing.T, f assessmentFixture, probe func(context.Context, pgx.Tx) error) {
	t.Helper()
	for n := 1; ; n++ {
		var probed error
		err := f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
			probed = probe(ctx, &failingTx{Tx: tx, remaining: n})
			return errRollback
		})
		if !errors.Is(err, errRollback) {
			t.Fatalf("call %d: %v", n, err)
		}
		if probed == nil {
			if n < 3 {
				t.Fatalf("probe made only %d database calls", n-1)
			}
			return
		}
		if !errors.Is(probed, errInjected) {
			t.Fatalf("failing call %d returned %v", n, probed)
		}
	}
}

func TestPlanFactsReportEveryDatabaseFailure(t *testing.T) {
	t.Parallel()
	_, p := planInstalmentFixture(t)
	readyForBalance(t, p)
	account, _ := accountByRegistration(t, p, p.Registration)
	q := PlanFactsQuery{Store: p.store, Pack: p.Pack}
	cutoff := time.Date(2026, 4, 10, 0, 0, 0, 0, time.UTC)
	failEachCall(t, p, func(ctx context.Context, tx pgx.Tx) error {
		_, err := q.read(ctx, tx, account, cutoff)
		return err
	})
	failEachCall(t, p, func(ctx context.Context, tx pgx.Tx) error {
		_, err := q.readInstalments(ctx, tx, planReference)
		return err
	})
	failEachCall(t, p, func(ctx context.Context, tx pgx.Tx) error {
		_, err := q.readPosition(ctx, tx, planReference)
		return err
	})
	failEachCall(t, p, func(ctx context.Context, tx pgx.Tx) error {
		_, err := q.readActiveInstalments(ctx, tx, account)
		return err
	})
}

func TestPlanSettlementReportsEveryDatabaseFailure(t *testing.T) {
	t.Parallel()
	_, p := planInstalmentFixture(t)
	p.payPlan(t, "PLAN-ELEVEN", planReference, 11*1050_00)
	var j postedJournal
	err := p.store.QueryRow(t.Context(), `SELECT id, journal_reference, recorded_at FROM ledger_journal ORDER BY id DESC LIMIT 1`).
		Scan(&j.ID, &j.Reference, &j.RecordedAt)
	if err != nil {
		t.Fatal(err)
	}
	poster := journalPoster{pack: p.Pack}
	failEachCall(t, p, func(ctx context.Context, tx pgx.Tx) error {
		// Settle the last instalment inside the probe so the plan completes.
		if _, err := tx.(*failingTx).Tx.Exec(ctx, `UPDATE liability SET settlement='settled' WHERE origin='plan'`); err != nil {
			t.Fatal(err)
		}
		return poster.settleCompletedPlans(ctx, tx, j)
	})
}
