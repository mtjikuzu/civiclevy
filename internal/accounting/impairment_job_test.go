package accounting

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	januaryMonthEnd      = "2026-01-31"
	februaryMonthEnd     = "2026-02-28"
	oldArrearsDue        = "2024-12-31"
	oldArrearsPeriodFrom = "2024-12-01"
	oldArrearsPeriodTo   = "2025-01-01"
	oldArrearsLiability  = 50
	allowanceAccountCode = "1180"
	expenseAccountCode   = "5140"
	impairmentTaxType    = "vat"
	impairmentComponent  = "TAXLB"
)

func newImpairmentFixture(t *testing.T) postingFixture {
	t.Helper()
	f := newPostingFixture(t, allocationKind)
	f.clock = clock.NewFixedClock(time.Date(2026, 1, 20, 12, 0, 0, 0, time.UTC))
	insertOldArrearsLiability(t, f)
	postOldArrears(t, f, "100000.00")
	return f
}

func insertOldArrearsLiability(t *testing.T, f postingFixture) {
	t.Helper()
	_, err := f.store.Exec(t.Context(), `WITH created AS (
		INSERT INTO accounting.liability
			(id,account_id,origin,origin_reference,period_start,period_end,settlement)
		OVERRIDING SYSTEM VALUE VALUES ($1,$2,'return','old_vat',$3,$4,'open')
		RETURNING id)
		INSERT INTO accounting.liability_due_date (liability_id,due_on,statutory_due_on,cause,recorded_at)
		SELECT id,$5,$5,'first_posting','2024-12-15T00:00:00Z' FROM created`,
		oldArrearsLiability, f.account.ID, oldArrearsPeriodFrom, oldArrearsPeriodTo, oldArrearsDue)
	if err != nil {
		t.Fatal(err)
	}
}

func postOldArrears(t *testing.T, f postingFixture, amount string) {
	t.Helper()
	money, err := f.pack.Money(amount)
	if err != nil {
		t.Fatal(err)
	}
	entry := f.entry("old-arrears")
	entry.EffectiveOn = oldArrearsDue
	entry.Parts = []postingPart{{Amount: money, TaxType: impairmentTaxType, Component: impairmentComponent,
		Debit: postingTarget{AccountID: f.account.ID, LiabilityID: oldArrearsLiability}}}
	f.mustPost(t, entry)
}

func payDownOldArrears(t *testing.T, f postingFixture, amount string) {
	t.Helper()
	money, err := f.pack.Money(amount)
	if err != nil {
		t.Fatal(err)
	}
	entry := f.entry("old-arrears-paydown")
	entry.MovementInstruction = MovementInstruction{Kind: allocationKind, Source: accountingSource}
	entry.EffectiveOn = "2026-02-15"
	entry.Parts = []postingPart{{Amount: money, TaxType: impairmentTaxType, Component: impairmentComponent,
		Debit:  postingTarget{AccountID: f.account.ID},
		Credit: postingTarget{AccountID: f.account.ID, LiabilityID: oldArrearsLiability}}}
	f.mustPost(t, entry)
}

func monthEndWorker(t *testing.T, f postingFixture, asOf string) *JobWorker {
	t.Helper()
	date, err := time.Parse(time.DateOnly, asOf)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(date.Year(), date.Month(), date.Day(), 12, 0, 0, 0, time.UTC)
	return jobWorker(t, f.store, at)
}

func runMonthEndImpairment(t *testing.T, f postingFixture, asOf string) JobRun {
	t.Helper()
	w := monthEndWorker(t, f, asOf)
	snapshot, err := w.SnapshotAccounts(t.Context(), f.pack, asOf)
	if err != nil || snapshot.State != finished {
		t.Fatalf("snapshot %s = %+v, %v", asOf, snapshot, err)
	}
	run, err := w.ImpairmentFor(t.Context(), f.pack, asOf)
	if err != nil || run.State != finished {
		t.Fatalf("impairment %s = %+v, %v", asOf, run, err)
	}
	return run
}

func impairmentLedgerBalance(t *testing.T, f postingFixture, code string) int64 {
	t.Helper()
	var minor int64
	err := f.store.QueryRow(t.Context(), `SELECT
		coalesce(sum(amount_minor) FILTER (WHERE side='credit'),0)::bigint -
		coalesce(sum(amount_minor) FILTER (WHERE side='debit'),0)::bigint
		FROM accounting.ledger_line WHERE ledger_account=$1`, code).Scan(&minor)
	if err != nil {
		t.Fatal(err)
	}
	return minor
}

type impairmentEntrySummary struct {
	kind                           string
	effective                      string
	debits, credits, taxpayerLines int64
}

func impairmentEntryAt(t *testing.T, f postingFixture, reference string) impairmentEntrySummary {
	t.Helper()
	var s impairmentEntrySummary
	err := f.store.QueryRow(t.Context(), `SELECT e.kind, e.effective_on::text,
		coalesce(sum(l.amount_minor) FILTER (WHERE l.side='debit'),0)::bigint,
		coalesce(sum(l.amount_minor) FILTER (WHERE l.side='credit'),0)::bigint,
		count(*) FILTER (WHERE l.account_id IS NOT NULL)
		FROM accounting.ledger_entry e JOIN accounting.ledger_line l ON l.entry_id=e.id
		WHERE e.source=$1 AND e.business_reference=$2
		GROUP BY e.kind, e.effective_on`, accountingSource, reference).
		Scan(&s.kind, &s.effective, &s.debits, &s.credits, &s.taxpayerLines)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func impairmentLineSides(t *testing.T, f postingFixture, reference string) string {
	t.Helper()
	var sides string
	err := f.store.QueryRow(t.Context(), `SELECT string_agg(l.ledger_account || ':' || l.side, ',' ORDER BY l.line_no)
		FROM accounting.ledger_entry e JOIN accounting.ledger_line l ON l.entry_id=e.id
		WHERE e.source=$1 AND e.business_reference=$2`, accountingSource, reference).Scan(&sides)
	if err != nil {
		t.Fatal(err)
	}
	return sides
}

func impairmentCounts(t *testing.T, f postingFixture) (journals, entries int) {
	t.Helper()
	err := f.store.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM accounting.ledger_journal),
		(SELECT count(*) FROM accounting.ledger_entry WHERE kind IN ($1,$2))`,
		impairmentKind, impairmentReversalKind).Scan(&journals, &entries)
	if err != nil {
		t.Fatal(err)
	}
	return journals, entries
}

func impairmentRunCount(t *testing.T, f postingFixture) int {
	t.Helper()
	var count int
	err := f.store.QueryRow(t.Context(), `SELECT count(*) FROM accounting.job_run
		WHERE kind=$1 AND state='finished'`, impairmentKind).Scan(&count)
	if err != nil {
		t.Fatal(err)
	}
	return count
}

func taxpayerRevision(t *testing.T, f postingFixture) int {
	t.Helper()
	var revision int
	err := f.store.QueryRow(t.Context(), `SELECT revision FROM accounting.taxpayer_account WHERE id=$1`,
		f.account.ID).Scan(&revision)
	if err != nil {
		t.Fatal(err)
	}
	return revision
}

func assertGeneralChain(t *testing.T, f postingFixture, want int) {
	t.Helper()
	var count, revision int
	err := f.store.QueryRow(t.Context(), `SELECT count(*), coalesce(max(revision),0)
		FROM accounting.account_chain WHERE account_id=0`).Scan(&count, &revision)
	if err != nil || count != want || revision != want {
		t.Fatalf("general chain count=%d revision=%d, %v, want %d", count, revision, err, want)
	}
}

func TestImpairmentMonthEndPostsAllowance(t *testing.T) {
	t.Parallel()
	f := newImpairmentFixture(t)
	run := runMonthEndImpairment(t, f, januaryMonthEnd)
	if run.Kind != impairmentKind || run.AsOf != januaryMonthEnd ||
		run.Processed != 1 || run.Checkpoint != januaryMonthEnd {
		t.Fatalf("impairment run = %+v", run)
	}
	if got := impairmentLedgerBalance(t, f, allowanceAccountCode); got != 5_000_000 {
		t.Fatalf("allowance balance = %d, want 5000000", got)
	}
	if got := impairmentLedgerBalance(t, f, expenseAccountCode); got != -5_000_000 {
		t.Fatalf("impairment expense balance = %d, want -5000000", got)
	}
	entry := impairmentEntryAt(t, f, impairmentReferencePrefix+januaryMonthEnd)
	if entry.kind != impairmentKind || entry.effective != januaryMonthEnd ||
		entry.debits != 5_000_000 || entry.credits != 5_000_000 || entry.taxpayerLines != 0 {
		t.Fatalf("impairment entry = %+v", entry)
	}
	if got := impairmentLineSides(t, f, impairmentReferencePrefix+januaryMonthEnd); got != "5140:debit,1180:credit" {
		t.Fatalf("impairment lines = %q", got)
	}
	if revision := taxpayerRevision(t, f); revision != 1 {
		t.Fatalf("taxpayer revision = %d, want 1", revision)
	}
	assertGeneralChain(t, f, 1)
	w := monthEndWorker(t, f, januaryMonthEnd)
	again, err := w.ImpairmentFor(t.Context(), f.pack, januaryMonthEnd)
	if err != nil || again.ID != run.ID {
		t.Fatalf("finished run on replay = %+v, %v", again, err)
	}
	if journals, entries := impairmentCounts(t, f); journals != 2 || entries != 1 {
		t.Fatalf("after replay journals=%d entries=%d, want 2 and 1", journals, entries)
	}
}

func TestImpairmentMonthEndUnchangedPostsNothing(t *testing.T) {
	t.Parallel()
	f := newImpairmentFixture(t)
	first := runMonthEndImpairment(t, f, januaryMonthEnd)
	second := runMonthEndImpairment(t, f, februaryMonthEnd)
	if second.ID == first.ID || second.AsOf != februaryMonthEnd || second.State != finished {
		t.Fatalf("second run = %+v, first = %+v", second, first)
	}
	if journals, entries := impairmentCounts(t, f); journals != 2 || entries != 1 {
		t.Fatalf("unchanged month journals=%d entries=%d, want 2 and 1", journals, entries)
	}
	if got := impairmentLedgerBalance(t, f, allowanceAccountCode); got != 5_000_000 {
		t.Fatalf("allowance after unchanged month = %d", got)
	}
	assertGeneralChain(t, f, 1)
}

func TestImpairmentMonthEndDecreasePostsReversal(t *testing.T) {
	t.Parallel()
	f := newImpairmentFixture(t)
	runMonthEndImpairment(t, f, januaryMonthEnd)
	f.clock = clock.NewFixedClock(time.Date(2026, 2, 15, 12, 0, 0, 0, time.UTC))
	payDownOldArrears(t, f, "60000.00")
	revision := taxpayerRevision(t, f)
	run := runMonthEndImpairment(t, f, februaryMonthEnd)
	if run.AsOf != februaryMonthEnd || run.State != finished {
		t.Fatalf("reversal run = %+v", run)
	}
	if got := impairmentLedgerBalance(t, f, allowanceAccountCode); got != 2_000_000 {
		t.Fatalf("allowance after paydown = %d, want 2000000", got)
	}
	if got := impairmentLedgerBalance(t, f, expenseAccountCode); got != -2_000_000 {
		t.Fatalf("impairment expense after paydown = %d, want -2000000", got)
	}
	entry := impairmentEntryAt(t, f, impairmentReferencePrefix+februaryMonthEnd)
	if entry.kind != impairmentReversalKind || entry.effective != februaryMonthEnd ||
		entry.debits != 3_000_000 || entry.credits != 3_000_000 || entry.taxpayerLines != 0 {
		t.Fatalf("reversal entry = %+v", entry)
	}
	if got := impairmentLineSides(t, f, impairmentReferencePrefix+februaryMonthEnd); got != "1180:debit,5140:credit" {
		t.Fatalf("reversal lines = %q", got)
	}
	if got := taxpayerRevision(t, f); got != revision {
		t.Fatalf("reversal changed taxpayer revision from %d to %d", revision, got)
	}
	assertGeneralChain(t, f, 2)
	if journals, entries := impairmentCounts(t, f); journals != 4 || entries != 2 {
		t.Fatalf("after paydown journals=%d entries=%d, want 4 and 2", journals, entries)
	}
}

func TestImpairmentSchedulerRunsMonthEndOnce(t *testing.T) {
	t.Parallel()
	f := newImpairmentFixture(t)
	at := time.Date(2026, 1, 31, 12, 0, 0, 0, time.UTC)
	wantNext := time.Date(2026, 1, 31, 22, 0, 0, 0, time.UTC)
	next, err := BuildImpairment(t.Context(), f.store, f.pack, clock.NewFixedClock(at))
	if err != nil || !next.Equal(wantNext) {
		t.Fatalf("no-snapshot next = %v, %v, want %v", next, err, wantNext)
	}
	if _, entries := impairmentCounts(t, f); entries != 0 {
		t.Fatalf("posted without a month-end snapshot: entries=%d", entries)
	}
	w := monthEndWorker(t, f, januaryMonthEnd)
	if _, err := w.SnapshotAccounts(t.Context(), f.pack, januaryMonthEnd); err != nil {
		t.Fatal(err)
	}
	next, err = BuildImpairment(t.Context(), f.store, f.pack, clock.NewFixedClock(at))
	if err != nil || !next.Equal(wantNext) || impairmentRunCount(t, f) != 1 {
		t.Fatalf("month-end build = %v, %v, runs=%d", next, err, impairmentRunCount(t, f))
	}
	if _, entries := impairmentCounts(t, f); entries != 1 {
		t.Fatalf("month-end entries = %d, want 1", entries)
	}
	next, err = BuildImpairment(t.Context(), f.store, f.pack, clock.NewFixedClock(at))
	if err != nil || !next.Equal(wantNext) || impairmentRunCount(t, f) != 1 {
		t.Fatalf("repeated build = %v, %v, runs=%d", next, err, impairmentRunCount(t, f))
	}
}

func TestImpairmentSchedulerRetriesAndStops(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var logs bytes.Buffer
		go RunImpairment(ctx, nil, &countrypack.Pack{}, clock.NewFixedClock(time.Time{}),
			slog.New(slog.NewTextHandler(&logs, nil)))
		synctest.Wait()
		time.Sleep(time.Minute)
		synctest.Wait()
		cancel()
		synctest.Wait()
		if n := strings.Count(logs.String(), "accounting impairment failed"); n != 2 {
			t.Fatalf("impairment attempts = %d, want 2", n)
		}
	})
}

func TestImpairmentRequiresMonthEndSnapshot(t *testing.T) {
	t.Parallel()
	f := newImpairmentFixture(t)
	w := monthEndWorker(t, f, januaryMonthEnd)
	if _, err := w.ImpairmentFor(t.Context(), f.pack, januaryMonthEnd); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("impairment without snapshot = %v", err)
	}
	if _, entries := impairmentCounts(t, f); entries != 0 {
		t.Fatalf("posted without snapshot: entries=%d", entries)
	}
	if runs := impairmentRunCount(t, f); runs != 0 {
		t.Fatalf("finished run without snapshot = %d", runs)
	}
}

func TestImpairmentRefusesSnapshotArrearsDisagreement(t *testing.T) {
	t.Parallel()
	f := newImpairmentFixture(t)
	w := monthEndWorker(t, f, januaryMonthEnd)
	snapshot, err := w.SnapshotAccounts(t.Context(), f.pack, januaryMonthEnd)
	if err != nil {
		t.Fatal(err)
	}
	insertBogusSnapshot(t, f, snapshot.Cutoff)
	if _, err := w.ImpairmentFor(t.Context(), f.pack, januaryMonthEnd); err == nil {
		t.Fatal("mismatched month-end snapshot accepted")
	}
	if _, entries := impairmentCounts(t, f); entries != 0 {
		t.Fatalf("mismatched snapshot posted entries=%d", entries)
	}
	if runs := impairmentRunCount(t, f); runs != 0 {
		t.Fatalf("mismatched snapshot finished runs=%d", runs)
	}
}

func insertBogusSnapshot(t *testing.T, f postingFixture, cutoff time.Time) {
	t.Helper()
	var id int64
	err := f.store.QueryRow(t.Context(), `INSERT INTO accounting.taxpayer_account
		(registration_reference,taxpayer_reference,tax_type,currency)
		VALUES ('reg-bogus','tp-bogus',$1,$2) RETURNING id`, impairmentTaxType, f.pack.Currency).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.store.Exec(t.Context(), `INSERT INTO accounting.account_snapshot
		(account_id,cutoff,revision,debit_minor,credit_minor,reserved_minor,available_minor,
		 collectable_arrears_minor,component_balances)
		VALUES ($1,$2,0,0,0,0,0,1234,'[]'::jsonb)`, id, cutoff)
	if err != nil {
		t.Fatal(err)
	}
}

func TestImpairmentRefusesPackWithoutBands(t *testing.T) {
	t.Parallel()
	f := newImpairmentFixture(t)
	w := monthEndWorker(t, f, januaryMonthEnd)
	if _, err := w.SnapshotAccounts(t.Context(), f.pack, januaryMonthEnd); err != nil {
		t.Fatal(err)
	}
	f.pack.Accounting.Impairment.AgeBands = nil
	if _, err := w.ImpairmentFor(t.Context(), f.pack, januaryMonthEnd); !errors.Is(err, countrypack.ErrMissingPolicy) {
		t.Fatalf("missing bands = %v", err)
	}
	if _, entries := impairmentCounts(t, f); entries != 0 {
		t.Fatalf("missing bands posted entries=%d", entries)
	}
}
