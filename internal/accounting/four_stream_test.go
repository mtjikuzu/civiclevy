package accounting

import (
	"errors"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/jobs"
)

func runFourStreams(t *testing.T, job FourStreamReconciliation) ReconciliationRun {
	t.Helper()
	if err := job.RunDaily(t.Context(), "weekly"); err != nil {
		t.Fatal(err)
	}
	var id int64
	err := job.Store.QueryRow(t.Context(), "SELECT max(id) FROM accounting.job_run WHERE kind=$1", job.Name()).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	var run ReconciliationRun
	h := NewReconciliationHandler(job.Store, job.Pack, job.Clock)
	getLedgerResource(t, h, accountOfficer(), "/api/v1/reconciliation-runs/"+strconv.FormatInt(id, 10), http.StatusOK, &run)
	if run.Kind != "four_stream_reconciliation" || run.State != finished || run.Processed != 1 || run.Differences == nil {
		t.Fatalf("weekly run = %+v", run)
	}
	return run
}

func weeklyClock() clock.FixedClock {
	return clock.NewFixedClock(time.Date(2026, 2, 23, 12, 0, 0, 0, time.UTC))
}

func TestJL48FourStreamsAgree(t *testing.T) {
	t.Parallel()
	f := newReceiptReadFixture(t)
	f.post(t, f.Handoff("JAN", 30000))
	f.deliverPayment(t, "paid", f.ClearedPayment("PAY-1", 150000))
	bank := bankFixture{store: f.store, handler: NewBankStatementHandler(f.store, f.Pack, f.Clock)}
	file := statementCSV(1, matchValueDate, "0.00", matchAmount, statementLineCSV(matchEntryRef, matchValueDate, matchAmount, ""))
	bank.upload(t, checker(matchTreasuryID, treasuryRole), matchBank, file, http.StatusOK, "", "")
	run := runFourStreams(t, FourStreamReconciliation{Store: f.store, Pack: f.Pack, Clock: weeklyClock()})
	if run.AsOf != matchOutsideDate || len(run.Differences) != 0 {
		t.Fatalf("balanced week = %+v", run)
	}
}

func TestJL21MissingBankLineRecordedOnceInApprovedRange(t *testing.T) {
	t.Parallel()
	m := matchingSetup(t)
	p := checker(matchTreasuryID, treasuryRole)
	file := statementCSV(1, matchValueDate, "0.00", "0.00",
		statementLineCSV(matchEntryRef, matchValueDate, "1.00", ""),
		statementLineCSV(matchEntryTwo, matchValueDate, "-1.00", ""))
	m.bank().upload(t, p, matchBank, file, http.StatusOK, "", "")
	b := decodeReconciliation(t, m.call(t, p, reconciliationPath, reconciliationDay, http.StatusOK, ""))
	request := RequestsPath + b.RequestReference
	m.call(t, p, request+submitPath, revOne, http.StatusOK, "")
	m.call(t, checker(firstSigner, supervisorRole), request+decisionPath, approveTwo, http.StatusOK, "")
	postMatchVoucher(t, m.requestFixture, receiptDraftBody(matchSmall), matchReceiptOne)

	job := FourStreamReconciliation{Store: m.service.store, Pack: m.service.pack, Clock: weeklyClock()}
	run := runFourStreams(t, job)
	if len(run.Differences) != 1 {
		t.Fatalf("missing bank movement = %+v", run)
	}
	d := run.Differences[0]
	if d.Stream != "bank_statement" || d.Subject != matchBank || d.Side != "" ||
		d.Expected != matchSmall || d.Found != "0.00" || d.State != differenceOpen {
		t.Fatalf("difference = %+v", d)
	}
	replay := runFourStreams(t, job)
	if replay.ID != run.ID || len(replay.Differences) != 1 || replay.Differences[0] != d {
		t.Fatalf("repeat changed evidence = %+v", replay)
	}
}

func TestFourStreamsReconcileIndependentTotalsAndCatchUp(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t, refundKind)
	// Deliberately post without the assessment and receipt source rows.
	// The refund takes back the whole payment, leaving zero net credit.
	payment := f.payment()
	payment.EffectiveOn = "2026-02-01"
	refund := postingEntry{
		MovementInstruction: MovementInstruction{Kind: refundKind, Source: testPayments},
		BusinessReference:   "refund-1", EffectiveOn: payment.EffectiveOn,
		Parts: []postingPart{{Amount: f.amount, TaxType: "vat",
			Debit: postingTarget{AccountID: f.account.ID, CreditID: 7}}},
	}
	if _, err := f.post(t.Context(), f.entry("unbacked"), payment, refund); err != nil {
		t.Fatal(err)
	}
	// The cash tag and the chart now identify different bank accounts.
	for i, b := range f.pack.Accounting.BankAccounts {
		if b.Code == "cash" {
			f.pack.Accounting.BankAccounts[i].Code = "till"
		}
	}
	// Sunday evening UTC is already Monday in the pack.
	job := FourStreamReconciliation{Store: f.store, Pack: f.pack,
		Clock: clock.NewFixedClock(time.Date(2026, 2, 1, 22, 0, 0, 0, time.UTC))}
	first := runFourStreams(t, job)
	if first.AsOf != payment.EffectiveOn || len(first.Differences) != 4 {
		t.Fatalf("first week = %+v", first)
	}
	want := []struct{ stream, subject, expected, found string }{
		{"assessments", "vat", "0.00", "12.34"},
		{"cash", "cash", "12.34", "0.00"},
		{"cash", "till", "0.00", "12.34"},
		{"receipts_refunds", "vat", "-12.34", "0.00"},
	}
	for i, w := range want {
		d := first.Differences[i]
		if d.Stream != w.stream || d.Subject != w.subject || d.Expected != w.expected || d.Found != w.found {
			t.Fatalf("difference %d = %+v, want %+v", i, d, w)
		}
	}
	job.Clock = weeklyClock()
	last := runFourStreams(t, job)
	var weeks int
	err := f.store.QueryRow(t.Context(), "SELECT count(*) FROM job_run WHERE kind=$1 AND state='finished'", job.Name()).Scan(&weeks)
	if err != nil || weeks != 4 || last.AsOf != matchOutsideDate || len(last.Differences) != 0 {
		t.Fatalf("catch-up = %+v, weeks = %d, %v", last, weeks, err)
	}
}

func TestFourStreamsResumeWithFrozenBankEvidence(t *testing.T) {
	t.Parallel()
	m := matchingSetup(t)
	job := FourStreamReconciliation{Store: m.service.store, Pack: m.service.pack, Clock: weeklyClock()}
	ctx := t.Context()
	claimed, err := job.weeklyRun(ctx, job.Store, job.Clock.Now().AddDate(0, 0, -1))
	if err != nil {
		t.Fatal(err)
	}
	file := statementCSV(1, matchValueDate, "0.00", matchSmall, statementLineCSV(matchEntryRef, matchValueDate, matchSmall, ""))
	m.bank().upload(t, checker(matchTreasuryID, treasuryRole), matchBank, file, http.StatusOK, "", "")
	lease, err := jobs.Claim(ctx, job.Store, job.Clock, claimed.leaseKey(), claimed.Cutoff)
	if err != nil || lease == nil {
		t.Fatalf("claim weekly lease: %v", err)
	}
	if err := job.RunDaily(ctx, "concurrent"); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("concurrent claim = %v", err)
	}
	job.Clock = clock.NewFixedClock(claimed.Cutoff.Add(2 * time.Minute))
	resumed := runFourStreams(t, job)
	if resumed.ID != claimed.ID || len(resumed.Differences) != 0 {
		t.Fatalf("late import changed frozen evidence = %+v", resumed)
	}
	job.Pack.Timezone = ""
	if err := job.RunDaily(ctx, "invalid"); err == nil {
		t.Fatal("reconciled without pack timezone")
	}
}

func TestFourStreamsCannotReportAgreementWithoutBankAccess(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	job := FourStreamReconciliation{Store: f.store, Pack: f.pack, Clock: weeklyClock()}
	f.balanceFixtureSQL(t, "REVOKE SELECT ON accounting.bank_statement FROM civiclevy_accounting_runtime")
	if err := job.RunDaily(t.Context(), "unavailable-bank"); err == nil {
		t.Fatal("reconciled without access to bank evidence")
	}
	var runs int
	err := f.store.QueryRow(t.Context(), "SELECT count(*) FROM job_run WHERE kind=$1", job.Name()).Scan(&runs)
	if err != nil || runs != 0 {
		t.Fatalf("runs after failed input read = %d, %v", runs, err)
	}
	f.balanceFixtureSQL(t, "GRANT SELECT ON accounting.bank_statement TO civiclevy_accounting_runtime")
	if run := runFourStreams(t, job); len(run.Differences) != 0 {
		t.Fatalf("empty week after recovery = %+v", run)
	}
}
