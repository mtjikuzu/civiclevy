package accounting

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

func openSweepAccount(t *testing.T, f assessmentFixture, registration, taxpayer, taxType string) TaxpayerAccount {
	t.Helper()
	var account TaxpayerAccount
	err := f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		account, err = FindOrOpenAccount(ctx, tx, f.Pack,
			AccountKey{Registration: registration, TaxType: taxType, Currency: f.Pack.Currency}, taxpayer)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return account
}

func paySweepCredit(t *testing.T, f assessmentFixture, registration, ref string, minor int64) {
	t.Helper()
	payload := f.ClearedPayment(ref, minor)
	target := payload["target"].(acctest.Payload)
	target["registration_reference"], target["tax_type"] = registration, "vat"
	raw := handoffJSON(t, payload)
	if err := f.service.ReceivePayment(t.Context(), paymentcontract.Source, ref, raw); err != nil {
		t.Fatalf("payment %s: %v", ref, err)
	}
}

type sweepDebt struct {
	registration, taxpayer, taxType string
	reference, start, end, due      string
	minor                           int64
}

func postSweepDebt(t *testing.T, f assessmentFixture, debt sweepDebt) {
	t.Helper()
	payload := f.Handoff(debt.reference, debt.minor)
	payload["registration_reference"] = debt.registration
	payload["taxpayer_reference"] = debt.taxpayer
	payload["tax_type"], payload["return_type"] = debt.taxType, sweepReturnType(debt.taxType)
	payload["period_start"], payload["period_end"] = debt.start, debt.end
	payload["due_date"], payload["statutory_due_date"] = debt.due, debt.due
	f.post(t, payload)
}

func sweepReturnType(taxType string) string {
	if taxType == "paye" {
		return "paye_monthly"
	}
	return "vat_monthly"
}

func processCreditSweep(t *testing.T, f assessmentFixture, runID int64) JobRun {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	run, err := ProcessCreditSweep(ctx, f.store, f.Clock, f.Pack, runID)
	if err != nil {
		t.Fatalf("process credit sweep: %v", err)
	}
	return run
}

func runCreditSweep(t *testing.T, f assessmentFixture, req CreditSweepRequest) CreditSweepRun {
	t.Helper()
	started, err := StartCreditSweep(t.Context(), f.store, f.Clock, f.Pack, req)
	if err != nil {
		t.Fatal(err)
	}
	if done := processCreditSweep(t, f, started.ID); done.State != finished {
		t.Fatalf("sweep run state = %s, want finished", done.State)
	}
	view, err := loadCreditSweepRun(t.Context(), f.store, started.ID)
	if err != nil {
		t.Fatal(err)
	}
	if view.State != finished {
		t.Fatalf("sweep view state = %s, want finished", view.State)
	}
	return view
}

func accountWithCreditAndDebt(t *testing.T, f assessmentFixture, credit, debt int64) {
	t.Helper()
	openSweepAccount(t, f, f.Registration, f.Taxpayer, "vat")
	paySweepCredit(t, f, f.Registration, "SWEEP-CREDIT", credit)
	postSweepDebt(t, f, sweepDebt{
		registration: f.Registration, taxpayer: f.Taxpayer, taxType: "vat",
		reference: "SWEEP-DEBT", start: "2026-01-01", end: "2026-02-01", due: "2026-02-20", minor: debt,
	})
}

func TestCreditSweepAllocatesUnspentCredit(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	accountWithCreditAndDebt(t, f, 30_000, 50_000)
	view := runCreditSweep(t, f, CreditSweepRequest{})
	if len(view.Allocations) != 1 {
		t.Fatalf("allocations = %+v", view.Allocations)
	}
	allocation := view.Allocations[0]
	if allocation.Amount != "300.00" || allocation.Component != "TAXLB" ||
		allocation.Kind != allocationKind || allocation.AccountReference == "" {
		t.Fatalf("allocation = %+v", allocation)
	}
	var ok bool
	err := f.store.QueryRow(t.Context(), `SELECT l.settlement='part_settled'
		AND b.debit_minor-b.credit_minor=20000
		AND cr.spent_minor=30000 AND cr.granted_minor=30000
		AND (SELECT count(*) FROM allocation)=1
		AND (SELECT amount_minor FROM allocation)=30000
		AND e.kind='allocation' AND e.source=$1 AND e.effective_on=c.effective_on
		AND j.id IS NOT NULL
		FROM liability l JOIN liability_balance b ON b.liability_id=l.id
		CROSS JOIN credit_balance cr JOIN credit c ON c.id=cr.credit_id
		JOIN allocation a ON a.credit_id=c.id
		JOIN ledger_entry e ON e.id=a.entry_id
		JOIN ledger_journal j ON j.id=e.journal_id`, accountingSource).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("sweep posting state = %v, %v", ok, err)
	}
	checkLiabilityProjection(t, f.store)
}

func TestCreditSweepSecondRunPostsNothing(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	accountWithCreditAndDebt(t, f, 30_000, 50_000)
	runCreditSweep(t, f, CreditSweepRequest{})
	var entries int
	if err := f.store.QueryRow(t.Context(), `SELECT count(*) FROM ledger_entry`).Scan(&entries); err != nil {
		t.Fatal(err)
	}
	second := runCreditSweep(t, f, CreditSweepRequest{})
	if len(second.Allocations) != 0 || second.Processed != 0 {
		t.Fatalf("second sweep = %+v", second)
	}
	if again := processCreditSweep(t, f, second.ID); again.State != finished {
		t.Fatalf("finished sweep reprocessed = %+v", again)
	}
	var after int
	if err := f.store.QueryRow(t.Context(), `SELECT count(*) FROM ledger_entry`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != entries {
		t.Fatalf("second sweep wrote %d new entries", after-entries)
	}
}

func TestCreditSweepResumesFromCheckpoint(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	for i := range 4 {
		registration := "SWEEP-REG-" + string(rune('A'+i))
		ref := "SWEEP-REF-" + string(rune('A'+i))
		openSweepAccount(t, f, registration, f.Taxpayer, "vat")
		paySweepCredit(t, f, registration, ref+"-PAY", 10_000)
		postSweepDebt(t, f, sweepDebt{
			registration: registration, taxpayer: f.Taxpayer, taxType: "vat",
			reference: ref + "-DEBT", start: "2026-01-01", end: "2026-02-01", due: "2026-02-20", minor: 20_000,
		})
	}
	run, err := StartCreditSweep(t.Context(), f.store, f.Clock, f.Pack, CreditSweepRequest{})
	if err != nil {
		t.Fatal(err)
	}
	worker := jobWorker(t, f.store, f.Clock.Now())
	service, err := creditSweepService(f.Pack)
	if err != nil {
		t.Fatal(err)
	}
	item := creditSweepItem(f.Pack, f.Clock, service)
	err = worker.Run(t.Context(), creditSweepKind, run.ID, func(ctx context.Context, tx pgx.Tx, current JobRun) (string, error) {
		if current.Processed == 2 {
			return "", ErrStopJob
		}
		return item(ctx, tx, current)
	})
	if !errors.Is(err, ErrStopJob) {
		t.Fatalf("stopped run error = %v", err)
	}
	stoppedRun, err := loadJob(t.Context(), f.store, run.ID)
	if err != nil || stoppedRun.State != stopped || stoppedRun.Processed != 2 {
		t.Fatalf("stopped run = %+v, %v", stoppedRun, err)
	}
	if err := worker.Run(t.Context(), creditSweepKind, run.ID, item); err != nil {
		t.Fatal(err)
	}
	resumed, err := loadJob(t.Context(), f.store, run.ID)
	if err != nil || resumed.State != finished || resumed.Processed != 4 {
		t.Fatalf("resumed run = %+v, %v", resumed, err)
	}
	var ok bool
	err = f.store.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM allocation)=4
		AND (SELECT count(*) FROM ledger_entry WHERE kind='allocation')=4
		AND (SELECT count(*) FROM (SELECT credit_id FROM allocation GROUP BY credit_id HAVING count(*)=1) each)=4
		AND (SELECT sum(amount_minor) FROM allocation)=40000
		AND (SELECT count(*) FROM credit_balance WHERE spent_minor=10000)=4
		AND (SELECT count(*) FROM liability WHERE settlement='part_settled')=4`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("resumed sweep allocated each account once = %v, %v", ok, err)
	}
}

func TestCreditSweepRejectsStartWhileActive(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	if _, err := StartCreditSweep(t.Context(), f.store, f.Clock, f.Pack, CreditSweepRequest{}); err != nil {
		t.Fatal(err)
	}
	_, err := StartCreditSweep(t.Context(), f.store, f.Clock, f.Pack, CreditSweepRequest{})
	requireRunningConflict(t, err)
}

func TestCreditSweepPreviewListsAllocationsAndGeneratedExclusion(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	openSweepAccount(t, f, f.Registration, f.Taxpayer, "vat")
	paySweepCredit(t, f, f.Registration, "SWEEP-PREVIEW-OK", 30_000)
	paySweepCredit(t, f, f.Registration, "SWEEP-PREVIEW-GEN", 5_000)
	postSweepDebt(t, f, sweepDebt{
		registration: f.Registration, taxpayer: f.Taxpayer, taxType: "vat",
		reference: "SWEEP-PREVIEW-DEBT", start: "2026-01-01", end: "2026-02-01", due: "2026-02-20", minor: 50_000,
	})
	err := f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "RESET ROLE"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE accounting.credit SET swept=true
			WHERE origin_reference='SWEEP-PREVIEW-GEN'`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "SET ROLE civiclevy_accounting_runtime")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	var journalsBefore int
	if err := f.store.QueryRow(t.Context(), `SELECT count(*) FROM ledger_journal`).Scan(&journalsBefore); err != nil {
		t.Fatal(err)
	}
	view := runCreditSweep(t, f, CreditSweepRequest{Preview: true})
	if !view.Preview || len(view.Allocations) != 1 || view.Allocations[0].Amount != "300.00" ||
		view.GeneratedLeftOut != 1 {
		t.Fatalf("preview run = %+v", view)
	}
	var ok bool
	err = f.store.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM ledger_journal)=$1
		AND (SELECT count(*) FROM allocation)=0
		AND (SELECT sum(spent_minor) FROM credit_balance)=0
		AND (SELECT b.debit_minor-b.credit_minor FROM liability_balance b LIMIT 1)=50000`,
		journalsBefore).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("preview posted nothing = %v, %v", ok, err)
	}
}

func TestCreditSweepCrossTaxReallocation(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	f.Pack.Accounting.Allocation.Sweep.CrossTax = true
	giving := openSweepAccount(t, f, "SWEEP-CROSS-A", f.Taxpayer, "vat")
	openSweepAccount(t, f, "SWEEP-CROSS-B", f.Taxpayer, "paye")
	paySweepCredit(t, f, "SWEEP-CROSS-A", "CROSS-CREDIT", 40_000)
	postSweepDebt(t, f, sweepDebt{
		registration: "SWEEP-CROSS-B", taxpayer: f.Taxpayer, taxType: "paye",
		reference: "CROSS-DEBT-NEW", start: "2026-01-01", end: "2026-02-01", due: "2026-02-20", minor: 25_000,
	})
	postSweepDebt(t, f, sweepDebt{
		registration: "SWEEP-CROSS-B", taxpayer: f.Taxpayer, taxType: "paye",
		reference: "CROSS-DEBT-OLD", start: "2025-12-01", end: "2026-01-01", due: "2026-01-25", minor: 10_000,
	})
	view := runCreditSweep(t, f, CreditSweepRequest{})
	if len(view.Allocations) != 2 || view.Allocations[0].Amount != "100.00" ||
		view.Allocations[1].Amount != "250.00" {
		t.Fatalf("cross allocations = %+v", view.Allocations)
	}
	for _, cross := range view.Allocations {
		if cross.Kind != reallocationMovementKind ||
			cross.SourceAccountReference == "" || cross.AccountReference == cross.SourceAccountReference {
			t.Fatalf("cross allocation = %+v", cross)
		}
	}
	var ok bool
	err := f.store.QueryRow(t.Context(), `
		SELECT (SELECT count(*) FROM ledger_entry WHERE kind='reallocation')=1
		AND (SELECT count(*) FROM ledger_entry WHERE kind='allocation')=1
		AND (SELECT count(*) FROM allocation)=2
		AND (SELECT count(*) FROM liability WHERE settlement='settled')=2
		AND (SELECT spent_minor FROM credit_balance WHERE credit_id=$1)=35000
		AND EXISTS (
			SELECT FROM credit c JOIN credit_balance b ON b.credit_id=c.id
			WHERE c.origin='reallocation' AND c.swept
				AND b.granted_minor=35000 AND b.spent_minor=35000)
		AND EXISTS (
			SELECT FROM ledger_entry e
			JOIN ledger_line dr ON dr.entry_id=e.id AND dr.side='debit'
			JOIN ledger_line cr ON cr.entry_id=e.id AND cr.side='credit'
			WHERE e.kind='reallocation'
				AND dr.credit_id=$1 AND dr.account_id=$2 AND dr.amount_minor=35000
				AND cr.account_id<>$2 AND cr.credit_id<>$1 AND cr.amount_minor=35000)`,
		givingCreditID(t, f, "CROSS-CREDIT"), giving.ID).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("cross reallocation state = %v, %v", ok, err)
	}
	var entries int
	if err := f.store.QueryRow(t.Context(), `SELECT count(*) FROM ledger_entry`).Scan(&entries); err != nil {
		t.Fatal(err)
	}
	second := runCreditSweep(t, f, CreditSweepRequest{})
	if len(second.Allocations) != 0 || second.Processed != 0 {
		t.Fatalf("second cross sweep = %+v", second)
	}
	var after int
	if err := f.store.QueryRow(t.Context(), `SELECT count(*) FROM ledger_entry`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != entries {
		t.Fatalf("second cross sweep wrote entries")
	}
}

func givingCreditID(t *testing.T, f assessmentFixture, origin string) int64 {
	t.Helper()
	var id int64
	if err := f.store.QueryRow(t.Context(),
		`SELECT id FROM credit WHERE origin_reference=$1`, origin).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestCreditSweepFollowsPackOrder(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	openSweepAccount(t, f, f.Registration, f.Taxpayer, "vat")
	paySweepCredit(t, f, f.Registration, "ORDER-CREDIT", 30_000)
	postSweepDebt(t, f, sweepDebt{
		registration: f.Registration, taxpayer: f.Taxpayer, taxType: "vat",
		reference: "ORDER-MAR", start: "2026-03-01", end: "2026-04-01", due: "2026-03-25", minor: 50_000,
	})
	postSweepDebt(t, f, sweepDebt{
		registration: f.Registration, taxpayer: f.Taxpayer, taxType: "vat",
		reference: "ORDER-JAN", start: "2026-01-01", end: "2026-02-01", due: "2026-01-25", minor: 50_000,
	})
	view := runCreditSweep(t, f, CreditSweepRequest{})
	if len(view.Allocations) != 1 || view.Allocations[0].Amount != "300.00" {
		t.Fatalf("ordered allocations = %+v", view.Allocations)
	}
	var janID, marID int64
	err := f.store.QueryRow(t.Context(), `SELECT
		(SELECT liability_id FROM assessment WHERE return_reference='ORDER-JAN'),
		(SELECT liability_id FROM assessment WHERE return_reference='ORDER-MAR')`).Scan(&janID, &marID)
	if err != nil {
		t.Fatal(err)
	}
	var ok bool
	err = f.store.QueryRow(t.Context(), `SELECT
		(SELECT credit_minor FROM liability_balance WHERE liability_id=$1 AND component='TAXLB')=30000
		AND (SELECT credit_minor FROM liability_balance WHERE liability_id=$2 AND component='TAXLB')=0
		AND (SELECT settlement FROM liability WHERE id=$1)='part_settled'
		AND (SELECT settlement FROM liability WHERE id=$2)='open'`, janID, marID).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("earlier due date cleared first = %v, %v", ok, err)
	}
}

func TestCreditSweepScopedToOneTaxpayer(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	for i, taxpayer := range []string{"TP-SCOPE-ONE", "TP-SCOPE-TWO"} {
		registration := "SCOPE-REG-" + string(rune('A'+i))
		ref := "SCOPE-REF-" + string(rune('A'+i))
		openSweepAccount(t, f, registration, taxpayer, "vat")
		paySweepCredit(t, f, registration, ref+"-PAY", 20_000)
		postSweepDebt(t, f, sweepDebt{
			registration: registration, taxpayer: taxpayer, taxType: "vat",
			reference: ref + "-DEBT", start: "2026-01-01", end: "2026-02-01", due: "2026-02-20", minor: 30_000,
		})
	}
	view := runCreditSweep(t, f, CreditSweepRequest{TaxpayerReference: "TP-SCOPE-ONE"})
	if view.TaxpayerReference != "TP-SCOPE-ONE" || len(view.Allocations) != 1 || view.Processed != 1 {
		t.Fatalf("scoped sweep = %+v", view)
	}
	var untouched bool
	err := f.store.QueryRow(t.Context(), `SELECT EXISTS (
		SELECT FROM taxpayer_account a JOIN credit c ON c.account_id=a.id
		JOIN credit_balance b ON b.credit_id=c.id
		WHERE a.taxpayer_reference='TP-SCOPE-TWO' AND b.spent_minor=0)`).Scan(&untouched)
	if err != nil || !untouched {
		t.Fatalf("other taxpayer untouched = %v, %v", untouched, err)
	}
}

func TestCreditSweepLeavesEarmarkedAdvanceCredit(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	olderDebtAndAdvance(t, f)
	view := runCreditSweep(t, f, CreditSweepRequest{})
	if len(view.Allocations) != 0 || view.Processed != 0 {
		t.Fatalf("sweep touched earmarked advance: %+v", view)
	}
	var ok bool
	err := f.store.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM allocation)=0
		AND (SELECT b.spent_minor FROM credit_balance b JOIN credit c ON c.id=b.credit_id
		     WHERE c.origin='advance')=0
		AND (SELECT debit_minor-credit_minor FROM liability_balance b
		     JOIN liability l ON l.id=b.liability_id
		     WHERE l.period_start=$1 AND l.period_end=$2)=500000`,
		olderPeriodStart, olderPeriodEnd).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("earmarked advance untouched = %v, %v", ok, err)
	}
}

func TestCreditSweepHelpers(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	ctx := t.Context()
	if after, err := sweepCheckpoint(""); err != nil || after != 0 {
		t.Fatalf("empty checkpoint = %d, %v", after, err)
	}
	if after, err := sweepCheckpoint("7"); err != nil || after != 7 {
		t.Fatalf("numeric checkpoint = %d, %v", after, err)
	}
	for _, bad := range []string{"x", "-1"} {
		if _, err := sweepCheckpoint(bad); !errors.Is(err, domain.ErrInvalid) {
			t.Fatalf("checkpoint %q = %v", bad, err)
		}
	}
	if _, err := StartCreditSweep(ctx, nil, f.Clock, f.Pack, CreditSweepRequest{}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("nil store start = %v", err)
	}
	if _, err := ProcessCreditSweep(ctx, nil, f.Clock, f.Pack, 1); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("nil store process = %v", err)
	}
	if err := (&reallocationPosting{}).post(ctx); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("nil reallocation tx = %v", err)
	}
	handler := ReallocationHandler()
	if err := handler.Handle(ctx, MovementInstruction{Kind: reallocationMovementKind, Source: accountingSource}); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("nil reallocation instruction = %v", err)
	}
	bad := *f.Pack
	bad.Accounting.PostingRules = slices.DeleteFunc(slices.Clone(f.Pack.Accounting.PostingRules),
		func(rule countrypack.PostingRule) bool { return rule.Kind == reallocationMovementKind })
	if _, err := creditSweepService(&bad); err == nil {
		t.Fatal("credit sweep service accepted a pack without a reallocation rule")
	}
	other := startTestJob(t, jobWorker(t, f.store, f.Clock.Now()), "other")
	worker := jobWorker(t, f.store, f.Clock.Now())
	if _, err := worker.RunCreditSweep(ctx, f.Pack, other.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("wrong kind run = %v", err)
	}
	if _, err := loadCreditSweepRun(ctx, f.store, other.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("wrong kind read = %v", err)
	}
	var txErr error
	_ = f.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, txErr = loadSweepParams(ctx, tx, other.ID)
		return nil
	})
	if !errors.Is(txErr, domain.ErrNotFound) {
		t.Fatalf("wrong kind params = %v", txErr)
	}
}
