package accounting

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
)

const february = "2026-02"

func TestPeriodTotalsMatchThousandJournals(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	if _, err := OpenCurrentPeriod(ctx, f.store, f.pack, f.clock); err != nil {
		t.Fatal(err)
	}
	// Bulk insert balanced journals through the real database guards. Reverse
	// the sides on alternate journals and vary the amounts and tax types.
	_, err := f.store.Exec(ctx, `WITH journals AS (
		INSERT INTO ledger_journal (journal_reference, recorded_at, posting_period, actor, pack_version)
		SELECT 'bulk-' || i, $1, $2, 'worker', $3 FROM generate_series(1,1000) i
		RETURNING id, journal_reference
	), entries AS (
		INSERT INTO ledger_entry (journal_id, source, kind, business_reference, content_sha256, effective_on, currency)
		SELECT id, 'test', 'adjustment', journal_reference, repeat('a',64), '2026-01-01', $4 FROM journals
		RETURNING id, journal_id
	)
	INSERT INTO ledger_line (entry_id, line_no, ledger_account, side, amount_minor, tax_type)
	SELECT id, n, CASE WHEN (journal_id + n) % 2 = 0 THEN '1010' ELSE '1030' END,
		CASE n WHEN 1 THEN 'debit' ELSE 'credit' END, journal_id,
		CASE WHEN journal_id % 3 = 0 THEN 'payroll' ELSE 'vat' END
	FROM entries CROSS JOIN generate_series(1,2) n`, f.clock.Now(), february, f.pack.Edition, f.pack.Currency)
	if err != nil {
		t.Fatal(err)
	}
	runPeriodWorker(t, f)
	checkPeriodTotals(t, f.store)
	checkAccountTotal(t, f.store, february, "0", "payroll", 166833, 166833)
	checkAccountTotal(t, f.store, february, "1000", "vat", 333667, 333667)
}

// Exercise startup catch-up and cancellation with the service's polling loop.
func runPeriodWorker(t *testing.T, f postingFixture) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	w := jobWorker(t, f.store, f.clock.Now())
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.RunPeriodTotals(ctx, f.pack, slog.New(slog.DiscardHandler))
	}()
	defer func() {
		cancel()
		<-done
	}()
	for {
		var complete bool
		err := f.store.QueryRow(ctx, `SELECT EXISTS (SELECT FROM job_run WHERE kind=$1 AND state='finished')`, periodTotals).Scan(&complete)
		if err != nil {
			t.Fatal(err)
		}
		if complete {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func checkPeriodTotals(t *testing.T, db *Store) {
	t.Helper()
	var mismatches int
	err := db.QueryRow(t.Context(), `WITH expected AS (
		SELECT j.posting_period AS period, l.ledger_account, l.tax_type,
			sum(CASE WHEN side='debit' THEN amount_minor ELSE 0 END) AS debit,
			sum(CASE WHEN side='credit' THEN amount_minor ELSE 0 END) AS credit, max(j.id) AS last_id
		FROM ledger_journal j JOIN ledger_entry e ON e.journal_id=j.id
		JOIN ledger_line l ON l.entry_id=e.id GROUP BY 1,2,3
	)
	SELECT count(*) FROM expected FULL JOIN period_total USING (period, ledger_account, tax_type)
	WHERE (debit, credit, last_id) IS DISTINCT FROM (debit_minor, credit_minor, built_through_journal_id)`).Scan(&mismatches)
	if err != nil || mismatches != 0 {
		t.Fatalf("period totals differing from journal lines = %d, %v", mismatches, err)
	}
}

func checkAccountTotal(t *testing.T, db *Store, period, code, tax string, debit, credit int64) {
	t.Helper()
	got, err := ReadPeriodTotal(t.Context(), db, period, code, tax)
	if err != nil || got.DebitMinor != debit || got.CreditMinor != credit {
		t.Fatalf("%s %s %s = %+v, %v, want debit %d credit %d", period, code, tax, got, err, debit, credit)
	}
}

func TestPeriodTotalsRestartCountsEachJournalOnce(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	first, err := f.post(ctx, f.entry("first"), f.payment())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.post(ctx, f.entry("second")); err != nil {
		t.Fatal(err)
	}
	w := jobWorker(t, f.store, f.clock.Now())
	id, err := w.periodTotalRun(ctx, f.pack)
	if err != nil {
		t.Fatal(err)
	}
	err = w.Run(ctx, periodTotals, id, func(ctx context.Context, tx pgx.Tx, run JobRun) (string, error) {
		if run.Processed == 1 {
			return "", ErrStopJob
		}
		return extendPeriodPage(ctx, tx, run, 1)
	})
	if !errors.Is(err, ErrStopJob) {
		t.Fatal(err)
	}
	partial := trialRead(t, f, february)
	if partial.TotalsCurrent || partial.CompleteThroughJournal != first.Reference {
		t.Fatalf("trial balance at stopped checkpoint = %+v", partial)
	}
	checkAccountTotal(t, f.store, february, "1000", "vat", 2468, 0)
	checkAccountTotal(t, f.store, february, "4100", "vat", 0, 1234)
	checkPartialInquiry(t, f, first)
	f.clock = clock.NewFixedClock(first.RecordedAt.Add(31 * 24 * time.Hour))
	if _, err := f.post(ctx, f.entry("third")); err != nil {
		t.Fatal(err)
	}
	restarted := jobWorker(t, f.store, f.clock.Now())
	if err := restarted.ExtendPeriodTotals(ctx, f.pack); err != nil {
		t.Fatal(err)
	}
	run, err := loadJob(ctx, f.store, id)
	if err != nil || run.State != finished || run.Processed != 2 {
		t.Fatalf("resumed run = %+v, %v", run, err)
	}
	checkAccountTotal(t, f.store, february, "4100", "vat", 0, 2468)
	checkAccountTotal(t, f.store, "2026-03", "4100", "vat", 0, 0)
	for range 2 {
		if err := restarted.ExtendPeriodTotals(ctx, f.pack); err != nil {
			t.Fatal(err)
		}
	}
	checkAccountTotal(t, f.store, "2026-03", "4100", "vat", 0, 1234)
	checkPeriodTotals(t, f.store)
}

func TestPeriodTotalsWaitForEarlierJournalAndStopAtCutoff(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	at := f.clock.Now()
	w := jobWorker(t, f.store, at)
	// The lower ID commits last and has a later recording instant.
	// The worker must not step past it to count the visible journal.
	err := f.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := (journalRequest{Actor: "worker"}).insertJournal(ctx, tx, at.Add(time.Minute), february, f.pack.Edition)
		if err != nil {
			return err
		}
		if _, err := f.post(ctx, f.entry("visible")); err != nil {
			return err
		}
		var acquired bool
		err = w.db.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended('accounting.journal_window', 0))`).Scan(&acquired)
		if acquired {
			return errors.New("journal window could close before the earlier writer committed")
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.ExtendPeriodTotals(ctx, f.pack); err != nil {
		t.Fatal(err)
	}
	checkAccountTotal(t, f.store, february, "1100", "vat", 0, 0)
	later := jobWorker(t, f.store, at.Add(time.Minute))
	if err := later.ExtendPeriodTotals(ctx, f.pack); err != nil {
		t.Fatal(err)
	}
	checkAccountTotal(t, f.store, february, "1100", "vat", 1234, 0)
}
