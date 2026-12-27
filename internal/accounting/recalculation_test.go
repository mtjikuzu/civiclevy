package accounting

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const (
	recalculationStart = "2026-01-01"
	backdatedValueDay  = "2026-01-10"
)

func processRecalculation(t *testing.T, f assessmentFixture) JobRun {
	t.Helper()
	worker := jobWorker(t, f.store, f.Clock.Now())
	run, err := worker.ProcessRecalculation(t.Context(), f.Pack)
	if err != nil {
		t.Fatalf("process recalculation: %v", err)
	}
	return run
}

func ledgerEntryCount(t *testing.T, f assessmentFixture) int {
	t.Helper()
	var count int
	if err := f.store.QueryRow(t.Context(), `SELECT count(*) FROM ledger_entry`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func principalFirstFixture(t *testing.T) assessmentFixture {
	t.Helper()
	f := assessmentFixture{Fixtures: acctest.New(t)}
	f.Clock = clock.NewFixedClock(time.Date(2026, 1, 30, 12, 0, 0, 0, time.UTC))
	// This example pays principal in full even though interest is already posted.
	f.Pack.Accounting.Allocation.ComponentOrder = []string{
		"TAXLB", "INTRES", "RPPIN", "LPPEN", "LFPEN", "LRPEN", "RPPISTL", "SUSPS",
	}
	f.setupAssessment(t, f.Clock)
	return f
}

func TestRecalculationReversesInterestAfterBackdatedPayment(t *testing.T) {
	t.Parallel()
	f := principalFirstFixture(t)
	latePaymentAssessment(t, f, "BACKDATE", recalculationStart)
	charges := latePaymentCharges(t, f)
	original := bringInterest(t, f, charges, "2026-01-30")
	if original == 0 {
		t.Fatal("interest through the 30th did not post")
	}
	f.payValue(t, "BACKDATE-PAY", backdatedValueDay, 1_000_000)
	assertQuery(t, f, `SELECT (SELECT count(*)=1 AND bool_and(cause='allocation'
		AND from_day='2026-01-10' AND queued_at='2026-01-30 12:00:00+00' AND done_at IS NULL) FROM recalculation)`)
	done := processRecalculation(t, f)
	if done.State != finished || done.Processed != 1 || done.Failed != 0 {
		t.Fatalf("payment recalculation = %+v", done)
	}
	assertQuery(t, f, fmt.Sprintf(`SELECT
		(SELECT count(*) FROM ledger_entry WHERE kind='interest_reversal')=1
		AND (SELECT count(*) FROM ledger_entry WHERE kind='interest')=1
		AND (SELECT count(*) FROM charge WHERE component='INTRES')=2
		AND (SELECT count(*)=1 AND bool_and(posted_minor=-6904 AND due_minor=2959
			AND basis_minor=1000000 AND covers_from='2026-01-01' AND covers_to='2026-01-30')
			FROM charge WHERE component='INTRES' AND posted_minor<0)
		AND EXISTS (SELECT FROM ledger_entry r JOIN charge c ON c.entry_id=r.id
			WHERE r.kind='interest_reversal' AND r.reverses_entry_id=%d
			  AND r.effective_on='2026-01-30' AND r.source='urn:civiclevy:accounting')
		AND (SELECT coalesce(sum(posted_minor),0)=2959 FROM charge WHERE component='INTRES')
		AND (SELECT debit_minor-credit_minor=2959 FROM liability_balance WHERE component='INTRES')
		AND (SELECT count(*) FROM recalculation WHERE done_at IS NOT NULL)=1`, original))
	before := ledgerEntryCount(t, f)
	again, err := jobWorker(t, f.store, f.Clock.Now()).ProcessRecalculation(t.Context(), f.Pack)
	if err != nil || again.ID != 0 || ledgerEntryCount(t, f) != before {
		t.Fatalf("second recalculation = %+v, %v", again, err)
	}
	checkLiabilityProjection(t, f.store)
}

func TestRecalculationReversesChargesAfterDeemedReplacement(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	deemed := f.Handoff(returnToAmend, 800000)
	setLate(deemed, 800000, lateDays, 1, lateFiledDate, true)
	f.deliverHandoff(t, deemed)
	run, err := StartChargesRun(t.Context(), f.store, f.Clock, f.Pack, "2026-02-10")
	if err != nil {
		t.Fatal(err)
	}
	if done := processChargesRun(t, f, run.ID); done.State != finished || done.Processed != 1 {
		t.Fatalf("charges run = %+v", done)
	}
	actual := f.amendment("deemed_replacement", 800000, 300000)
	setLate(actual, 300000, 5, 1, "2026-02-09", false)
	f.deliverHandoff(t, actual)
	assertQuery(t, f, `SELECT (SELECT count(*)=1 AND bool_and(done_at IS NULL) FROM recalculation)`)
	// A failure on the second component must also undo the first one.
	incomplete := *f.Pack
	incomplete.Accounting.Penalties = nil
	worker := jobWorker(t, f.store, f.Clock.Now())
	if _, err := worker.ProcessRecalculation(t.Context(), &incomplete); !errors.Is(err, countrypack.ErrMissingPolicy) {
		t.Fatalf("missing penalty policy = %v", err)
	}
	assertQuery(t, f, `SELECT NOT EXISTS (SELECT FROM ledger_entry WHERE kind='interest_reversal')
		AND EXISTS (SELECT FROM recalculation WHERE done_at IS NULL)`)
	done := processRecalculation(t, f)
	if done.State != finished || done.Processed != 1 || done.Failed != 1 {
		t.Fatalf("replacement retry = %+v", done)
	}
	assertQuery(t, f, `SELECT
		(SELECT count(*) FROM ledger_entry WHERE kind='interest_reversal')=1
		AND (SELECT count(*) FROM ledger_entry WHERE kind='late_payment_penalty_reversal')=1
		AND (SELECT count(*) FROM ledger_entry WHERE kind='late_filing_penalty_reversal')=1
		AND (SELECT array_agg(posted_minor ORDER BY entry_id) FROM charge
			WHERE component='INTRES')=ARRAY[1841,-1151]::bigint[]
		AND (SELECT array_agg(posted_minor ORDER BY entry_id) FROM charge
			WHERE component='LPPEN')=ARRAY[80000,-50000]::bigint[]
		AND (SELECT array_agg(posted_minor ORDER BY entry_id) FROM charge
			WHERE component='LFPEN')=ARRAY[40000,-25000]::bigint[]
		AND (SELECT debit_minor-credit_minor FROM liability_balance WHERE component='INTRES')=690
		AND (SELECT debit_minor-credit_minor FROM liability_balance WHERE component='LPPEN')=30000
		AND (SELECT debit_minor-credit_minor FROM liability_balance WHERE component='LFPEN')=15000
		AND (SELECT count(*) FROM recalculation WHERE done_at IS NOT NULL)=1`)
	checkLiabilityProjection(t, f.store)
}

func TestQueuedRecalculationMakesBalanceIncompleteUntilDone(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	latePaymentAssessment(t, f, "BALANCE-Q", recalculationStart)
	charges := latePaymentCharges(t, f)
	if bringInterest(t, f, charges, "2026-01-20") == 0 {
		t.Fatal("interest did not post")
	}
	f.payValue(t, "BALANCE-Q-PAY", backdatedValueDay, 400_000)
	query := BalanceQuery{Store: f.store, Pack: f.Pack}
	key := AccountKey{Registration: f.Registration, TaxType: "vat", Currency: f.Pack.Currency}
	now := f.Clock.Now()
	if b, err := query.Balance(t.Context(), key, now); !errors.Is(err, ErrBalanceIncomplete) ||
		b != (BalanceSnapshot{}) || string(ErrBalanceIncomplete.Code()) != "balance_incomplete" {
		t.Fatalf("queued balance = %+v, %v", b, err)
	}
	waitForRecalculation(t, f)
	var reference string
	if err := f.store.QueryRow(t.Context(), `SELECT account_reference FROM taxpayer_account`).Scan(&reference); err != nil {
		t.Fatal(err)
	}
	if b, err := query.Balance(t.Context(), key, now); err != nil || b.Reference != reference {
		t.Fatalf("done balance = %+v, %v", b, err)
	}
}

func waitForRecalculation(t *testing.T, f assessmentFixture) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	stoppedWorker := make(chan struct{})
	go func() {
		defer close(stoppedWorker)
		RunRecalculations(ctx, f.store, f.Pack, f.Clock, slog.Default())
	}()
	defer func() {
		cancel()
		<-stoppedWorker
	}()
	for {
		var done bool
		if err := f.store.QueryRow(ctx, `SELECT EXISTS (SELECT FROM job_run
			WHERE kind='recalculation' AND state='finished' AND processed=1)`).Scan(&done); err != nil {
			t.Fatal(err)
		}
		if done {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestDueDateChangeQueuesAndRestatesInterest(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	latePaymentAssessment(t, f, "DUE-Q", "2026-02-01")
	charges := latePaymentCharges(t, f)
	if bringInterest(t, f, charges, "2026-02-10") == 0 {
		t.Fatal("interest did not post")
	}
	receiver := DueDateReceiver{Store: f.store, Clock: f.Clock,
		ObligationReference: func(registration, returnType, start string) string {
			return registration + "/" + returnType + "/" + start
		}}
	change := dueDateChange{
		PayloadSchema:   domain.VersionOne("ObligationDueDateChanged"),
		Obligation:      receiver.ObligationReference(f.Registration, "vat_monthly", recalculationStart),
		PreviousDueDate: "2026-02-01", NewDueDate: "2026-02-12", Cause: "extension",
	}
	if err := receiver.Receive(t.Context(), "due-change", f.Registration, handoffJSON(t, change)); err != nil {
		t.Fatal(err)
	}
	assertQuery(t, f, `SELECT (SELECT count(*)=1 AND bool_and(cause='due_date_change'
		AND from_day='2026-02-01' AND done_at IS NULL) FROM recalculation)`)
	worker := jobWorker(t, f.store, f.Clock.Now())
	claimedRun, err := worker.Start(t.Context(), recalculationKind, "2026-02-16", f.Pack.Edition)
	if err != nil {
		t.Fatal(err)
	}
	f.Clock = clock.NewFixedClock(f.Clock.Now().Add(time.Minute))
	receiver.Clock = f.Clock
	change.PreviousDueDate, change.NewDueDate, change.Cause = change.NewDueDate, "2026-02-04", "restoration"
	if err := receiver.Receive(t.Context(), "restore", f.Registration, handoffJSON(t, change)); err != nil {
		t.Fatal(err)
	}
	if done := processRecalculation(t, f); done.ID != claimedRun.ID || done.State != finished || done.Processed != 1 {
		t.Fatalf("recalculation run = %+v", done)
	}
	assertQuery(t, f, `SELECT
		(SELECT count(*) FROM ledger_entry WHERE kind='interest_reversal')=1
		AND (SELECT array_agg(posted_minor ORDER BY entry_id) FROM charge
			WHERE component='INTRES')=ARRAY[3288,-3288]::bigint[]
		AND (SELECT covers_from='2026-02-10' AND covers_to='2026-02-10'
			AND due_minor=0 AND basis_minor=0 FROM charge WHERE component='INTRES'
			ORDER BY entry_id DESC LIMIT 1)
		AND (SELECT debit_minor-credit_minor FROM liability_balance WHERE component='INTRES')=0
		AND (SELECT count(*) FROM recalculation WHERE done_at IS NOT NULL)=1`)
	assertQuery(t, f, `SELECT count(*)=1 FROM recalculation WHERE done_at IS NULL AND from_day='2026-02-04'`)
	processRecalculation(t, f)
	assertQuery(t, f, `SELECT sum(posted_minor)=2301 FROM charge WHERE component='INTRES'`)
	checkLiabilityProjection(t, f.store)
}

func TestAllocationPathBringsQueuedRecalculationUpToDate(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	latePaymentAssessment(t, f, "ALLOC-Q", recalculationStart)
	charges := latePaymentCharges(t, f)
	if bringInterest(t, f, charges, "2026-01-20") == 0 {
		t.Fatal("interest did not post")
	}
	f.payValue(t, "FIRST-PAY", backdatedValueDay, 1_000_000)
	assertQuery(t, f, `SELECT (SELECT count(*)=1 AND bool_and(done_at IS NULL
		AND from_day='2026-01-10') FROM recalculation)`)
	rates := f.Pack.Accounting.Interest.Rates
	f.Pack.Accounting.Interest.Rates = nil
	const paymentRef = "SECOND-PAY"
	payment := f.ClearedPayment(paymentRef, 10_000)
	payment["value_date"] = "2026-01-25"
	if err := f.service.ReceivePayment(t.Context(), paymentcontract.Source, paymentRef, handoffJSON(t, payment)); err == nil {
		t.Fatal("allocated despite missing interest rates")
	}
	assertQuery(t, f, `SELECT NOT EXISTS (SELECT FROM receipt WHERE payment_reference='SECOND-PAY')
		AND EXISTS (SELECT FROM recalculation WHERE done_at IS NULL)`)
	f.Pack.Accounting.Interest.Rates = rates
	f.payValue(t, paymentRef, "2026-01-25", 10_000)
	assertQuery(t, f, `SELECT
		(SELECT count(*)=1 AND bool_and(done_at IS NOT NULL) FROM recalculation)
		AND (SELECT array_agg(posted_minor ORDER BY entry_id) FROM charge
			WHERE component='INTRES')=ARRAY[6575,-3592]::bigint[]
		AND (SELECT sum(posted_minor)=2983 FROM charge WHERE component='INTRES')
		AND (SELECT r.journal_id < p.journal_id
			FROM ledger_entry r, receipt rc JOIN ledger_entry p ON p.id=rc.entry_id
			WHERE r.kind='interest_reversal' AND rc.payment_reference='SECOND-PAY')`)
	checkLiabilityProjection(t, f.store)
}

// JL12. A sweep applies a January credit after three month-end charges.
// The correction belongs in April even though its effective day is in March.
func TestRecalculationAfterSweepLeavesClosedPeriodsIntact(t *testing.T) {
	t.Parallel()
	f := principalFirstFixture(t)
	openSweepAccount(t, f, f.Registration, f.Taxpayer, "vat")
	f.payValue(t, "EARLY-CREDIT", backdatedValueDay, 1_000_000)
	latePaymentAssessment(t, f, "QUARTER", recalculationStart)
	for _, month := range []time.Month{time.January, time.February, time.March} {
		at := time.Date(2026, month+1, 0, 12, 0, 0, 0, time.UTC)
		f.Clock = clock.NewFixedClock(at)
		bringInterest(t, f, latePaymentCharges(t, f), at.Format(time.DateOnly))
	}
	if err := f.store.WithTx(t.Context(), closeTestPeriod); err != nil {
		t.Fatal(err)
	}
	f.Clock = clock.NewFixedClock(time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC))
	runCreditSweep(t, f, CreditSweepRequest{})
	assertQuery(t, f, `SELECT count(*)=1 FROM recalculation WHERE done_at IS NULL`)
	processRecalculation(t, f)
	assertQuery(t, f, `SELECT
		(SELECT count(*) FROM accounting_period WHERE state='closed')=3
		AND (SELECT count(*) FROM ledger_entry WHERE kind='interest')=3
		AND (SELECT count(*)=1 AND bool_and(j.posting_period='2026-04' AND e.effective_on='2026-03-31')
			FROM ledger_entry e JOIN ledger_journal j ON j.id=e.journal_id WHERE e.kind='interest_reversal')
		AND (SELECT sum(posted_minor)=2959 FROM charge WHERE component='INTRES')`)
}

func TestRecalculationRefusesIncompleteConfiguration(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	latePaymentAssessment(t, f, "CONFIG", recalculationStart)
	bringInterest(t, f, latePaymentCharges(t, f), "2026-01-20")
	f.payValue(t, "CONFIG-PAY", backdatedValueDay, 400_000)
	worker := jobWorker(t, f.store, f.Clock.Now())
	pack := *f.Pack
	pack.Timezone = ""
	if _, err := worker.ProcessRecalculation(t.Context(), &pack); err == nil {
		t.Fatal("started a run without a statutory day")
	}
	pack = *f.Pack
	pack.Accounting.PostingRules = nil
	if _, err := worker.ProcessRecalculation(t.Context(), &pack); err == nil {
		t.Fatal("started recalculation without posting rules")
	}
	assertQuery(t, f, `SELECT count(*)=1 FROM recalculation WHERE done_at IS NULL`)
	// The claimed run must remain resumable when it cannot read prior charges.
	admin := postingFixture{store: f.store}
	runPrivileged(t, admin, "REVOKE SELECT ON accounting.charge FROM civiclevy_accounting_runtime")
	if _, err := worker.ProcessRecalculation(t.Context(), f.Pack); err == nil {
		t.Fatal("completed a run without access to posted charges")
	}
	runPrivileged(t, admin, "GRANT SELECT ON accounting.charge TO civiclevy_accounting_runtime")
	if run := processRecalculation(t, f); run.Processed != 1 || run.State != finished || run.Failed != 1 {
		t.Fatalf("retry after configuration repair = %+v", run)
	}
}

func TestRecalculationQueueFailureRollsBackPaymentAndSweep(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	openSweepAccount(t, f, f.Registration, f.Taxpayer, "vat")
	f.payValue(t, "SWEEP-INPUT", backdatedValueDay, 30_000)
	latePaymentAssessment(t, f, "QUEUE-FAILURE", recalculationStart)
	bringInterest(t, f, latePaymentCharges(t, f), "2026-01-20")
	ctx := t.Context()
	before := ledgerEntryCount(t, f)
	admin := postingFixture{store: f.store}
	const ref = "QUEUE-RETRY"
	payment := f.ClearedPayment(ref, 40_000)
	payment["value_date"] = backdatedValueDay
	raw := handoffJSON(t, payment)
	run, err := StartCreditSweep(ctx, f.store, f.Clock, f.Pack, CreditSweepRequest{})
	if err != nil {
		t.Fatal(err)
	}
	worker := jobWorker(t, f.store, f.Clock.Now())
	// Deny the enqueue first, then the pre-allocation read. Neither failure
	// may consume the credit or record a receipt that a retry would replay.
	for _, revoke := range []string{
		"REVOKE INSERT ON accounting.recalculation FROM civiclevy_accounting_runtime",
		"REVOKE SELECT ON accounting.recalculation FROM civiclevy_accounting_runtime",
	} {
		runPrivileged(t, admin, revoke)
		if err := f.service.ReceivePayment(ctx, paymentcontract.Source, ref, raw); err == nil {
			t.Fatal("payment committed with an unavailable queue")
		}
		if _, err := worker.RunCreditSweep(ctx, f.Pack, run.ID); err == nil {
			t.Fatal("sweep committed with an unavailable queue")
		}
		if ledgerEntryCount(t, f) != before {
			t.Fatal("incomplete allocation left journal entries")
		}
	}
	runPrivileged(t, admin, "GRANT INSERT, SELECT ON accounting.recalculation TO civiclevy_accounting_runtime")
	assertQuery(t, f, `SELECT NOT EXISTS (SELECT FROM recalculation)
		AND NOT EXISTS (SELECT FROM allocation)
		AND NOT EXISTS (SELECT FROM receipt WHERE payment_reference='QUEUE-RETRY')`)
	f.payValue(t, ref, backdatedValueDay, 40_000)
	if done := processCreditSweep(t, f, run.ID); done.State != finished || done.Failed != 2 {
		t.Fatalf("sweep retry = %+v", done)
	}
	assertQuery(t, f, `SELECT count(*)=2 AND count(done_at)=1 FROM recalculation`)
}

func TestLockedSweepLeavesRecalculationPending(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	openSweepAccount(t, f, f.Registration, f.Taxpayer, "vat")
	f.payValue(t, "UNALLOCATED", backdatedValueDay, 20_000)
	latePaymentAssessment(t, f, "LOCKED", recalculationStart)
	bringInterest(t, f, latePaymentCharges(t, f), "2026-01-20")
	f.payValue(t, "LATE-EVIDENCE", backdatedValueDay, 40_000)
	insertPendingLockRequest(t, f.store, "credit_reallocation", f.Taxpayer)
	before := ledgerEntryCount(t, f)
	skipped := runCreditSweep(t, f, CreditSweepRequest{})
	if skipped.JournalLockSkipped != 1 || ledgerEntryCount(t, f) != before {
		t.Fatalf("sweep posted despite open journal request: %+v", skipped)
	}
	assertQuery(t, f, `SELECT count(*)=1 FROM recalculation WHERE done_at IS NULL`)
}

func TestRecalculationCombinesBackdatedHoldAndLift(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	postHoldAssessment(t, f, "HELD-DEBT", 1_000_000)
	bringInterest(t, f, latePaymentCharges(t, f), holdThroughDay)
	holds := Holds{Store: f.store, Pack: f.Pack, Clock: f.Clock}
	const ref = "HELD-INTEREST"
	_, err := holds.Place(t.Context(), HoldPlacement{
		Source: holdAuditSource, Reference: ref, Kind: holdDisputeKind,
		Account: f.firstAccountReference(t), Liability: timelineLiability,
		EffectiveFrom: holdDay(t, holdStartDay),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := holds.Lift(t.Context(), HoldLift{
		Source: holdAuditSource, Reference: ref, EffectiveTo: holdDay(t, holdLiftDay),
	}); err != nil {
		t.Fatal(err)
	}
	if run := processRecalculation(t, f); run.State != finished || run.Processed != 1 {
		t.Fatalf("hold recalculation = %+v", run)
	}
	assertQuery(t, f, `SELECT
		(SELECT count(*)=2 AND count(done_at)=2 FROM recalculation)
		AND (SELECT count(*) FROM ledger_entry WHERE kind='interest_reversal')=1
		AND (SELECT sum(posted_minor)=8219 FROM charge WHERE component='INTRES')`)
}
