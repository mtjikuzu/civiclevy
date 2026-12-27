package accounting

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/accounting/charge"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func postOverdueChargesLiabilities(t *testing.T, f assessmentFixture, count int, due string) {
	t.Helper()
	base := time.Date(2021, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range count {
		start := base.AddDate(0, i, 0)
		end := start.AddDate(0, 1, 0)
		f.postPeriod(t, fmt.Sprintf("CHG-%02d", i+1),
			start.Format(time.DateOnly), end.Format(time.DateOnly), due, 1_000_000)
	}
}

func processChargesRun(t *testing.T, f assessmentFixture, runID int64) JobRun {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	run, err := ProcessChargesRun(ctx, f.store, f.Clock, f.Pack, runID)
	if err != nil {
		t.Fatalf("process charges run: %v", err)
	}
	return run
}

func bringInterest(t *testing.T, f assessmentFixture, charges *Service, day string) int64 {
	t.Helper()
	var id int64
	err := f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		id, err = charges.BringInterestUpToDate(ctx, tx, f.Pack, timelineLiability, day, f.Clock.Now(), 0)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestChargesJobChargesFiftyOverdueLiabilities(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	postOverdueChargesLiabilities(t, f, 50, "2026-01-01")
	run, err := StartChargesRun(t.Context(), f.store, f.Clock, f.Pack, "2026-01-30")
	if err != nil {
		t.Fatal(err)
	}
	if run.State != claimed || run.AsOf != "2026-01-30" || run.PackVersion != f.Pack.Edition ||
		!run.Cutoff.Equal(f.Clock.Now()) {
		t.Fatalf("started run = %+v", run)
	}
	done := processChargesRun(t, f, run.ID)
	if done.State != finished || done.Processed != 50 || done.Failed != 0 || done.FinishedAt == nil {
		t.Fatalf("finished run = %+v", done)
	}
	var ok bool
	err = f.store.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM (SELECT DISTINCT liability_id, component FROM charge) d)=100
		AND (SELECT count(*) FROM charge c JOIN ledger_entry e ON e.id=c.entry_id
		     JOIN ledger_line l ON l.entry_id=e.id
		     WHERE c.component='INTRES' AND c.covers_from='2026-01-01' AND c.covers_to='2026-01-30'
		       AND c.basis_minor=1000000 AND c.due_minor=9863 AND c.posted_minor=9863
		       AND NOT c.capped AND c.run_id=$1 AND e.kind='interest'
		       AND e.source='urn:civiclevy:accounting' AND e.effective_on='2026-01-30'
		       AND l.amount_minor=9863 AND l.component='INTRES' AND l.side='debit')=50
		AND (SELECT count(*) FROM charge
		     WHERE component='LPPEN' AND covers_to='2026-01-30' AND basis_minor=1000000
		       AND due_minor=100000 AND posted_minor=100000 AND run_id=$1)=50
		AND (SELECT count(*) FROM accounting.outbox
		     WHERE event_type='io.civiclevy.accounting.charge_posted'
		       AND data->>'component'='INTRES' AND coalesce(data->>'penalty_kind','')=''
		       AND data->>'taxpayer_reference'='TP-000001')=50
		AND (SELECT count(*) FROM accounting.outbox
		     WHERE event_type='io.civiclevy.accounting.charge_posted'
		       AND data->>'component'='LPPEN' AND data->>'penalty_kind'='late_payment'
		       AND data->>'taxpayer_reference'='TP-000001')=50`, run.ID).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("charges through the run day = %v, %v", ok, err)
	}
	checkLiabilityProjection(t, f.store)
}

func TestChargesJobResumesFromCheckpointAfterStop(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	postOverdueChargesLiabilities(t, f, 50, "2026-01-01")
	run, err := StartChargesRun(t.Context(), f.store, f.Clock, f.Pack, "2026-01-30")
	if err != nil {
		t.Fatal(err)
	}
	service, err := chargesService(f.Pack, f.Clock)
	if err != nil {
		t.Fatal(err)
	}
	worker := jobWorker(t, f.store, f.Clock.Now())
	item := chargesItem(f.Pack, service)
	err = worker.Run(t.Context(), chargesKind, run.ID, func(ctx context.Context, tx pgx.Tx, current JobRun) (string, error) {
		if current.Processed == 20 {
			return "", ErrStopJob
		}
		return item(ctx, tx, current)
	})
	if !errors.Is(err, ErrStopJob) {
		t.Fatalf("stop after 20 = %v", err)
	}
	paused, err := loadJob(t.Context(), f.store, run.ID)
	if err != nil || paused.State != stopped || paused.Processed != 20 || paused.Failed != 0 || paused.Checkpoint == "" {
		t.Fatalf("stopped run = %+v, %v", paused, err)
	}
	done := processChargesRun(t, f, run.ID)
	if done.State != finished || done.Processed != 50 {
		t.Fatalf("resumed run = %+v", done)
	}
	var ok bool
	err = f.store.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM charge)=100
		AND (SELECT count(*) FROM (SELECT DISTINCT liability_id, component FROM charge) d)=100
		AND (SELECT count(*) FROM charge WHERE run_id=$1)=100
		AND (SELECT count(*) FROM charge WHERE component='INTRES' AND due_minor=9863)=50
		AND (SELECT count(*) FROM ledger_entry
		     WHERE kind IN ('interest','late_payment_penalty'))=100`, run.ID).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("resume charged each liability once = %v, %v", ok, err)
	}
}

func TestChargesJobSecondRunSameDayPostsNothing(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	postOverdueChargesLiabilities(t, f, 3, "2026-01-01")
	first, err := StartChargesRun(t.Context(), f.store, f.Clock, f.Pack, "2026-01-30")
	if err != nil {
		t.Fatal(err)
	}
	if done := processChargesRun(t, f, first.ID); done.State != finished || done.Processed != 3 {
		t.Fatalf("first run = %+v", done)
	}
	counts := func() [4]int {
		t.Helper()
		var n [4]int
		err := f.store.QueryRow(t.Context(), `SELECT
			(SELECT count(*) FROM ledger_entry),
			(SELECT count(*) FROM ledger_journal),
			(SELECT count(*) FROM charge),
			(SELECT count(*) FROM accounting.outbox)`).Scan(&n[0], &n[1], &n[2], &n[3])
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := counts()
	second, err := StartChargesRun(t.Context(), f.store, f.Clock, f.Pack, "2026-01-30")
	if err != nil || second.ID == first.ID {
		t.Fatalf("second start = %+v, %v", second, err)
	}
	if done := processChargesRun(t, f, second.ID); done.State != finished {
		t.Fatalf("second run = %+v", done)
	}
	if again, err := ProcessChargesRun(t.Context(), f.store, f.Clock, f.Pack, first.ID); err != nil || again.State != finished {
		t.Fatalf("finished run reprocessed = %+v, %v", again, err)
	}
	if after := counts(); after != before {
		t.Fatalf("second run posted: before %v after %v", before, after)
	}
}

func TestChargesJobFreezesCutoff(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	f.postPeriod(t, "CUTOFF", "2025-12-01", "2026-01-01", "2026-01-01", 1_000_000)
	run, err := StartChargesRun(t.Context(), f.store, f.Clock, f.Pack, "2026-01-30")
	if err != nil {
		t.Fatal(err)
	}
	var accountID, liabilityID int64
	if err := f.store.QueryRow(t.Context(), `SELECT l.account_id,l.id FROM liability l
		WHERE l.liability_reference='LIAB-1'`).Scan(&accountID, &liabilityID); err != nil {
		t.Fatal(err)
	}
	rule, err := f.Pack.ResolvePostingRule(
		countrypack.PostingKey{Kind: assessmentReversalKind, TaxType: "vat"}, "2026-02-16")
	if err != nil {
		t.Fatal(err)
	}
	insertTimelineJournal(t, f, "JRN-AFTER-CUTOFF", run.Cutoff.Add(time.Hour), timelineEntrySpec{
		source: accountingSource, kind: assessmentReversalKind, businessReference: "adjustment/after-cutoff",
		effective: "2026-01-01", lines: []timelineLineSpec{
			{account: rule.Debit, side: "debit", amount: 400_000, taxType: "vat"},
			{account: rule.Credit, side: "credit", amount: 400_000, accountID: accountID, liabilityID: liabilityID,
				component: "TAXLB", taxType: "vat"},
		},
	})
	done := processChargesRun(t, f, run.ID)
	if done.State != finished || done.Processed != 1 {
		t.Fatalf("cutoff run = %+v", done)
	}
	var due int64
	if err := f.store.QueryRow(t.Context(),
		`SELECT due_minor FROM charge WHERE component='INTRES'`).Scan(&due); err != nil {
		t.Fatal(err)
	}
	if due != 9863 {
		t.Fatalf("interest through frozen cutoff = %d, want 9863", due)
	}
}

func TestInterestDueUsesPackPolicyRatesAndCap(t *testing.T) {
	t.Parallel()
	f := acctest.New(t)
	unpaid := chargeMoney(t, f.Pack, 1_000_000)
	timeline := PrincipalTimeline{{From: "2026-01-01", Unpaid: unpaid}}
	got, err := InterestDue(f.Pack, timeline, "2026-01-30")
	if err != nil || got.Amount.MinorUnits() != 9863 || got.Capped {
		t.Fatalf("reference interest = %+v, %v", got, err)
	}
	rate12, err := domain.ParseDecimal("0.12", 9)
	if err != nil {
		t.Fatal(err)
	}
	rate24, err := domain.ParseDecimal("0.24", 9)
	if err != nil {
		t.Fatal(err)
	}
	changed := *f.Pack
	changed.Accounting.Interest.Rates = countrypack.DatedTable[domain.Decimal]{
		{ID: "early", From: "2026-01-01", Until: "2026-01-16", Value: rate12},
		{ID: "late", From: "2026-01-16", Value: rate24},
	}
	got, err = InterestDue(&changed, timeline, "2026-01-30")
	if err != nil || got.Amount.MinorUnits() != 14_795 || got.Capped {
		t.Fatalf("rate change interest = %+v, %v", got, err)
	}
	capped := *f.Pack
	ratio, err := domain.ParseDecimal("0.001", 9)
	if err != nil {
		t.Fatal(err)
	}
	capped.Accounting.Interest.CapRatio = ratio
	got, err = InterestDue(&capped, timeline, "2026-01-30")
	if err != nil || got.Amount.MinorUnits() != 1000 || !got.Capped {
		t.Fatalf("capped interest = %+v, %v", got, err)
	}
	before, err := InterestDue(f.Pack, timeline, "2025-12-31")
	if err != nil || before.Amount.MinorUnits() != 0 || before.Capped {
		t.Fatalf("interest before due = %+v, %v", before, err)
	}
}

func TestInterestDueRejectsInvalidInputs(t *testing.T) {
	t.Parallel()
	f := acctest.New(t)
	timeline := PrincipalTimeline{{From: "2026-01-01", Unpaid: chargeMoney(t, f.Pack, 1_000_000)}}
	if _, err := InterestDue(nil, timeline, "2026-01-30"); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("nil pack = %v", err)
	}
	if _, err := InterestDue(f.Pack, nil, "2026-01-30"); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("empty timeline = %v", err)
	}
	if _, err := InterestDue(f.Pack, timeline, "not-a-day"); err == nil {
		t.Fatal("invalid day accepted")
	}
	noRates := *f.Pack
	noRates.Accounting.Interest.Rates = nil
	if _, err := InterestDue(&noRates, timeline, "2026-01-30"); !errors.Is(err, charge.ErrInterestRate) {
		t.Fatalf("missing rates = %v", err)
	}
	badCurrency := *f.Pack
	badCurrency.Currency = ""
	if _, err := InterestDue(&badCurrency, timeline, "2026-01-30"); err == nil {
		t.Fatal("missing currency accepted")
	}
}

func TestBringInterestUpToDatePostsRemainderOnce(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	latePaymentAssessment(t, f, "INT-1", "2026-01-01")
	charges := latePaymentCharges(t, f)
	first := bringInterest(t, f, charges, "2026-01-30")
	if first == 0 {
		t.Fatal("first bring-up posted nothing")
	}
	var ok bool
	err := f.store.QueryRow(t.Context(), `SELECT c.basis_minor=1000000 AND c.due_minor=9863
		AND c.posted_minor=9863 AND NOT c.capped
		AND c.covers_from='2026-01-01' AND c.covers_to='2026-01-30' AND c.run_id IS NULL
		AND e.kind='interest' AND e.source='urn:civiclevy:accounting'
		AND e.effective_on='2026-01-30' AND l.amount_minor=9863 AND l.component='INTRES'
		AND l.side='debit' AND l.liability_id=li.id
		FROM charge c JOIN ledger_entry e ON e.id=c.entry_id
		JOIN ledger_line l ON l.entry_id=e.id JOIN liability li ON li.id=c.liability_id
		WHERE c.entry_id=$1 AND li.liability_reference='LIAB-1'`, first).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("interest charge = %v, %v", ok, err)
	}
	if bringInterest(t, f, charges, "2026-01-30") != 0 {
		t.Fatal("second bring-up posted")
	}
	if bringInterest(t, f, charges, "2025-12-31") != 0 {
		t.Fatal("interest before the due date posted")
	}
	err = f.store.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM charge WHERE component='INTRES')=1
		AND (SELECT count(*) FROM ledger_entry WHERE kind='interest')=1`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("single interest posting = %v, %v", ok, err)
	}
	checkLiabilityProjection(t, f.store)
}

func TestBringInterestUpToDateRefusesInvalidInputs(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	charges := latePaymentCharges(t, f)
	latePaymentAssessment(t, f, "INT-ERR", "2026-02-01")
	err := f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := charges.BringInterestUpToDate(ctx, tx, f.Pack, timelineLiability, "not-a-day", f.Clock.Now(), 0)
		return err
	})
	if err == nil {
		t.Fatal("invalid day accepted")
	}
	err = f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := charges.BringInterestUpToDate(ctx, tx, f.Pack, "LIAB-MISSING", "2026-02-02", f.Clock.Now(), 0)
		return err
	})
	if !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing liability = %v", err)
	}
	if err := f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO liability
			(account_id, origin, origin_reference, period_start, period_end, settlement)
			SELECT id, 'fee', 'no-due-date', '2026-01-01', '2026-02-01', 'open'
			FROM liability WHERE liability_reference='LIAB-1'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var reference string
	if err := f.store.QueryRow(t.Context(), `SELECT liability_reference FROM liability
		WHERE origin_reference='no-due-date'`).Scan(&reference); err != nil {
		t.Fatal(err)
	}
	if err := f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		id, err := charges.BringInterestUpToDate(ctx, tx, f.Pack, reference, "2026-02-02", f.Clock.Now(), 0)
		if id != 0 {
			t.Fatalf("liability without due date posted %d", id)
		}
		return err
	}); err != nil {
		t.Fatalf("liability without due date = %v", err)
	}
}

func TestChargesDailyResumesStoppedRunAndSkipsFinishedDay(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	postOverdueChargesLiabilities(t, f, 1, "2026-02-01")
	day, err := f.Pack.LocalDay(f.Clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	run, err := StartChargesRun(t.Context(), f.store, f.Clock, f.Pack, day)
	if err != nil {
		t.Fatal(err)
	}
	worker := jobWorker(t, f.store, f.Clock.Now())
	err = worker.Run(t.Context(), chargesKind, run.ID, func(context.Context, pgx.Tx, JobRun) (string, error) {
		return "", ErrStopJob
	})
	if !errors.Is(err, ErrStopJob) {
		t.Fatalf("initial stop = %v", err)
	}
	job := Charges{Store: f.store, Pack: f.Pack, Clock: f.Clock}
	if job.Name() != chargesKind {
		t.Fatalf("job name = %q", job.Name())
	}
	if err := job.RunDaily(t.Context(), "daily"); err != nil {
		t.Fatal(err)
	}
	got, err := loadJob(t.Context(), f.store, run.ID)
	if err != nil || got.State != finished || got.Processed != 1 || got.AsOf != day {
		t.Fatalf("resumed daily run = %+v, %v", got, err)
	}
	if err := job.RunDaily(t.Context(), "daily-again"); err != nil {
		t.Fatal(err)
	}
	var ok bool
	err = f.store.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM job_run WHERE kind='charges')=1
		AND (SELECT count(*) FROM ledger_entry WHERE kind IN ('interest','late_payment_penalty'))=2
		AND (SELECT count(*) FROM charge WHERE covers_to=$1::text::date AND component='INTRES')=1
		AND (SELECT count(*) FROM charge WHERE covers_to=$1::text::date AND component='LPPEN')=1`, day).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("daily run count = %v, %v", ok, err)
	}
	next := Charges{Store: f.store, Pack: f.Pack, Clock: clock.NewFixedClock(f.Clock.Now().AddDate(0, 0, 1))}
	if err := next.RunDaily(t.Context(), "next-day"); err != nil {
		t.Fatal(err)
	}
	err = f.store.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM job_run WHERE kind='charges' AND state='finished')=2
		AND (SELECT count(*) FROM ledger_entry WHERE kind='interest')=2
		AND (SELECT count(*) FROM ledger_entry WHERE kind='late_payment_penalty')=1`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("next daily run = %v, %v", ok, err)
	}
	if err := (Charges{}).RunDaily(t.Context(), "missing"); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("empty daily job = %v", err)
	}
	emptyPack := &countrypack.Pack{}
	if err := (Charges{Store: f.store, Pack: emptyPack, Clock: f.Clock}).RunDaily(t.Context(), "zone"); err == nil {
		t.Fatal("missing timezone accepted")
	}
}

func TestChargesRunValidationAndConflicts(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	if _, err := StartChargesRun(t.Context(), nil, f.Clock, f.Pack, "2026-01-30"); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("nil store = %v", err)
	}
	if _, err := StartChargesRun(t.Context(), f.store, f.Clock, f.Pack, "not-a-day"); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("invalid day = %v", err)
	}
	if _, err := StartChargesRun(t.Context(), f.store, f.Clock, &countrypack.Pack{}, ""); err == nil {
		t.Fatal("default day without timezone accepted")
	}
	active, err := StartChargesRun(t.Context(), f.store, f.Clock, f.Pack, "")
	if err != nil {
		t.Fatal(err)
	}
	if day, err := f.Pack.LocalDay(active.Cutoff); err != nil || active.AsOf != day {
		t.Fatalf("default day = %q, want %q, %v", active.AsOf, day, err)
	}
	_, err = StartChargesRun(t.Context(), f.store, f.Clock, f.Pack, "2026-01-30")
	requireRunningConflict(t, err)
	other := startTestJob(t, jobWorker(t, f.store, f.Clock.Now()), "other")
	if _, err := ProcessChargesRun(t.Context(), f.store, f.Clock, f.Pack, other.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("other kind = %v", err)
	}
	if _, err := ProcessChargesRun(t.Context(), f.store, f.Clock, f.Pack, 99999); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing run = %v", err)
	}
	if _, err := ProcessChargesRun(t.Context(), nil, f.Clock, f.Pack, active.ID); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("nil process = %v", err)
	}
	withoutRules := *f.Pack
	withoutRules.Accounting.PostingRules = nil
	if _, err := chargesService(&withoutRules, f.Clock); err == nil {
		t.Fatal("missing posting rules accepted")
	}
	if _, err := ProcessChargesRun(t.Context(), f.store, f.Clock, &withoutRules, active.ID); err == nil {
		t.Fatal("run without posting rules succeeded")
	}
}

func TestChargeCheckpoint(t *testing.T) {
	t.Parallel()
	if after, err := chargeCheckpoint("12"); err != nil || after != 12 {
		t.Fatalf("checkpoint = %d, %v", after, err)
	}
	if after, err := chargeCheckpoint(""); err != nil || after != 0 {
		t.Fatalf("empty checkpoint = %d, %v", after, err)
	}
	if _, err := chargeCheckpoint("bad"); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("bad checkpoint = %v", err)
	}
}

func TestChargesJobFailsItemWhenPackPolicyIsMissing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, due string
		mutate    func(*countrypack.Pack)
	}{
		{"interest rate starts after the due date", "2025-12-01", func(*countrypack.Pack) {}},
		{"late payment penalty policy missing", "2026-01-01", func(p *countrypack.Pack) {
			p.Accounting.Penalties = nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAssessmentFixture(t)
			postOverdueChargesLiabilities(t, f, 1, tc.due)
			run, err := StartChargesRun(t.Context(), f.store, f.Clock, f.Pack, "2026-01-30")
			if err != nil {
				t.Fatal(err)
			}
			pack := *f.Pack
			tc.mutate(&pack)
			if _, err := ProcessChargesRun(t.Context(), f.store, f.Clock, &pack, run.ID); err == nil {
				t.Fatal("missing policy did not fail the item")
			}
			failed, err := loadJob(t.Context(), f.store, run.ID)
			if err != nil || failed.State != stopped || failed.Failed != 1 || failed.Processed != 0 {
				t.Fatalf("failed run = %+v, %v", failed, err)
			}
			assertQuery(t, f, `SELECT NOT EXISTS (SELECT FROM charge)
				AND NOT EXISTS (SELECT FROM ledger_entry WHERE kind IN ('interest','late_payment_penalty'))`)
		})
	}
}

func TestChargesDailyRejectsEmptyEdition(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	bad := *f.Pack
	bad.Edition = ""
	job := Charges{Store: f.store, Pack: &bad, Clock: f.Clock}
	if err := job.RunDaily(t.Context(), "bad-edition"); err == nil {
		t.Fatal("empty edition accepted")
	}
}
