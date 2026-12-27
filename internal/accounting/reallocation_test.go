package accounting

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func checkAllocationReversalEntry(t *testing.T, f assessmentFixture) {
	t.Helper()
	var ok bool
	err := f.store.QueryRow(t.Context(), `SELECT e.kind='allocation_reversal'
		AND d.ledger_account='1100' AND c.ledger_account='2100'
		AND d.liability_id=a.liability_id AND c.credit_id=a.credit_id
		AND d.amount_minor=a.amount_minor AND c.amount_minor=a.amount_minor
		AND e.journal_id=(SELECT r.journal_id FROM ledger_entry r
		    WHERE r.kind='assessment_reversal' ORDER BY r.id DESC LIMIT 1)
		FROM allocation a JOIN ledger_entry e ON e.id=a.entry_id
		JOIN ledger_line d ON d.entry_id=e.id AND d.side='debit'
		JOIN ledger_line c ON c.entry_id=e.id AND c.side='credit'
		WHERE a.reverses_allocation_id IS NOT NULL`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("allocation reversal entry = %t, %v", ok, err)
	}
}

func TestReplacementKeepsAllocationWithinAssessedAmount(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	f.deliverHandoff(t, f.Handoff(returnToAmend, 5_000_000))
	if err := f.pay(t, "PAID-PART", 3_000_000); err != nil {
		t.Fatal(err)
	}
	f.deliverHandoff(t, f.amendment(amendCause, 5_000_000, 4_500_000))
	f.checkTax(t, liabilityPartSettled, 1_500_000)
	checkLiabilityProjection(t, f.store)
	var ok bool
	err := f.store.QueryRow(t.Context(), `SELECT
		(SELECT coalesce(sum(CASE WHEN reverses_allocation_id IS NULL THEN amount_minor ELSE -amount_minor END),0) FROM allocation)=3000000
		AND (SELECT count(*) FROM allocation WHERE reverses_allocation_id IS NOT NULL)=0`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("allocation kept at 30000.00 = %t, %v", ok, err)
	}
}

func TestCancelFullyPaidLiabilityReturnsMoneyToCredit(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	f.deliverHandoff(t, f.Handoff(returnToAmend, 500_000))
	if err := f.pay(t, "PAID-FULL", 500_000); err != nil {
		t.Fatal(err)
	}
	f.deliverHandoff(t, f.amendment(cancelCause, 500_000, 0))
	f.checkTax(t, liabilityVoid, 0)
	checkLiabilityProjection(t, f.store)
	checkAllocationReversalEntry(t, f)
	var ok bool
	err := f.store.QueryRow(t.Context(), `SELECT
		(SELECT coalesce(sum(granted_minor-spent_minor),0) FROM credit_balance)=500000
		AND (SELECT count(*) FROM allocation WHERE reverses_allocation_id IS NOT NULL)=1
		AND (SELECT coalesce(sum(CASE WHEN reverses_allocation_id IS NULL THEN amount_minor ELSE -amount_minor END),0) FROM allocation)=0
		AND NOT EXISTS (SELECT FROM liability_balance WHERE debit_minor>credit_minor)`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("returned credit and released allocation = %t, %v", ok, err)
	}
}

func TestCancelReallocatesReturnedCreditToNextOpenDebt(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	f.deliverHandoff(t, f.Handoff(returnToAmend, 500_000))
	if err := f.pay(t, "PAID-JAN", 500_000); err != nil {
		t.Fatal(err)
	}
	nextDebt := f.Handoff("NEXT", 1_000_000)
	nextDebt["period_start"], nextDebt["period_end"] = "2025-12-01", "2026-01-01"
	nextDebt["due_date"], nextDebt["statutory_due_date"] = "2026-01-15", "2026-01-15"
	f.post(t, nextDebt)
	f.deliverHandoff(t, f.amendment(cancelCause, 500_000, 0))
	checkLiabilityProjection(t, f.store)
	var states string
	var available, allocations, reversals, nextRows, sameJournal int64
	err := f.store.QueryRow(t.Context(), `SELECT
		(SELECT string_agg(l.liability_reference||':'||l.settlement||':'||coalesce(b.debit_minor-b.credit_minor,0), ',' ORDER BY l.id)
		 FROM liability l LEFT JOIN liability_balance b ON b.liability_id=l.id AND b.component='TAXLB'),
		(SELECT coalesce(sum(granted_minor-spent_minor),0) FROM credit_balance),
		(SELECT count(*) FROM allocation),
		(SELECT count(*) FROM allocation WHERE reverses_allocation_id IS NOT NULL),
		(SELECT count(*) FROM allocation a WHERE a.reverses_allocation_id IS NULL
		    AND a.liability_id=(SELECT id FROM liability WHERE liability_reference='LIAB-2') AND a.amount_minor=500000),
		(SELECT count(*) FROM ledger_entry a JOIN ledger_entry r ON r.journal_id=a.journal_id
		    WHERE a.kind='allocation' AND r.kind='assessment_reversal' AND a.business_reference LIKE 'allocation/CR-%/%')`).
		Scan(&states, &available, &allocations, &reversals, &nextRows, &sameJournal)
	if err != nil || states != "LIAB-1:void:0,LIAB-2:part_settled:500000" || available != 0 ||
		allocations != 3 || reversals != 1 || nextRows != 1 || sameJournal != 1 {
		t.Fatalf("states=%q available=%d allocations=%d reversals=%d next=%d same=%d, %v",
			states, available, allocations, reversals, nextRows, sameJournal, err)
	}
}

func TestReplacementBelowPaidAmountReleasesExcessToCredit(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	f.deliverHandoff(t, f.Handoff(returnToAmend, 5_000_000))
	if err := f.pay(t, "PAID-PART", 3_000_000); err != nil {
		t.Fatal(err)
	}
	f.deliverHandoff(t, f.amendment(amendCause, 5_000_000, 2_500_000))
	f.checkTax(t, liabilitySettled, 0)
	checkLiabilityProjection(t, f.store)
	checkAllocationReversalEntry(t, f)
	var ok bool
	err := f.store.QueryRow(t.Context(), `SELECT
		(SELECT coalesce(sum(CASE WHEN reverses_allocation_id IS NULL THEN amount_minor ELSE -amount_minor END),0) FROM allocation)=2500000
		AND (SELECT coalesce(sum(granted_minor-spent_minor),0) FROM credit_balance)=500000
		AND (SELECT count(*) FROM allocation WHERE reverses_allocation_id IS NOT NULL)=1
		AND (SELECT count(*) FROM allocation WHERE reverses_allocation_id IS NULL)=2`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("excess released and reallocated = %t, %v", ok, err)
	}
}

func TestReplacementBelowMultipleAllocationsReleasesEveryExcessRow(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	f.deliverHandoff(t, f.Handoff(returnToAmend, 5_000_000))
	for _, reference := range []string{"PAY-ONE", "PAY-TWO", "PAY-THREE"} {
		if err := f.pay(t, reference, 1_000_000); err != nil {
			t.Fatal(err)
		}
	}
	f.deliverHandoff(t, f.amendment(amendCause, 5_000_000, 500_000))
	f.checkTax(t, liabilitySettled, 0)
	checkLiabilityProjection(t, f.store)
	var ok bool
	err := f.store.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM allocation WHERE reverses_allocation_id IS NOT NULL)=3
		AND (SELECT count(*) FROM allocation WHERE reverses_allocation_id IS NULL)=4
		AND (SELECT coalesce(sum(CASE WHEN reverses_allocation_id IS NULL THEN amount_minor ELSE -amount_minor END),0) FROM allocation)=500000
		AND (SELECT coalesce(sum(granted_minor-spent_minor),0) FROM credit_balance)=2500000
		AND (SELECT bool_and(EXISTS (SELECT 1 FROM allocation original
		    WHERE original.id=reversal.reverses_allocation_id AND original.amount_minor=reversal.amount_minor))
		    FROM allocation reversal WHERE reversal.reverses_allocation_id IS NOT NULL)`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("multiple excess rows released = %t, %v", ok, err)
	}
}

func TestReplacementUpwardPartSettlesPaidLiability(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	f.deliverHandoff(t, f.Handoff(returnToAmend, 5_000_000))
	if err := f.pay(t, "PAID-ALL", 5_000_000); err != nil {
		t.Fatal(err)
	}
	f.deliverHandoff(t, f.amendment(amendCause, 5_000_000, 6_000_000))
	f.checkTax(t, liabilityPartSettled, 1_000_000)
	checkLiabilityProjection(t, f.store)
}

func TestSecondAllocationReversalRefusedByDatabase(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	f.deliverHandoff(t, f.Handoff(returnToAmend, 500_000))
	if err := f.pay(t, "PAID-FULL", 500_000); err != nil {
		t.Fatal(err)
	}
	f.deliverHandoff(t, f.amendment(cancelCause, 500_000, 0))
	var carrier int64
	err := f.store.QueryRow(t.Context(), `SELECT e.id FROM ledger_entry e
		WHERE e.kind='assessment_reversal' ORDER BY e.id LIMIT 1`).Scan(&carrier)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.store.Exec(t.Context(), `INSERT INTO allocation
		(entry_id,credit_id,liability_id,component,amount_minor,policy,reverses_allocation_id)
		SELECT $1,credit_id,liability_id,component,amount_minor,policy,reverses_allocation_id
		FROM allocation WHERE reverses_allocation_id IS NOT NULL LIMIT 1`, carrier)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" || pgErr.ConstraintName != "allocation_reversed_once" {
		t.Fatalf("second allocation reversal = %v", err)
	}
}

func TestReallocationHelpersRejectUnknownTargetsAndBadMoney(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	f.deliverHandoff(t, f.Handoff(returnToAmend, 500_000))
	if err := f.pay(t, "PAID-HELPERS", 500_000); err != nil {
		t.Fatal(err)
	}
	var creditID, accountID int64
	err := f.store.QueryRow(t.Context(), `SELECT id, account_id FROM credit LIMIT 1`).Scan(&creditID, &accountID)
	if err != nil {
		t.Fatal(err)
	}
	poster := journalPoster{service: f.service, pack: f.Pack, clock: f.Clock}
	ctx := t.Context()
	err = f.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := poster.releaseExcessAllocations(ctx, tx, postedJournal{}, &resolvedJournal{}, 999_999); err == nil {
			t.Error("unknown liability accepted")
		}
		if err := poster.reallocateReturnedCredit(ctx, tx, returnedCreditReallocation{
			journal: postedJournal{Reference: "JRN-X"}, resolved: &resolvedJournal{day: "2026-02-16"},
			accountID: accountID, taxType: "vat", creditID: 999_999, minor: 100,
		}); err == nil {
			t.Error("unknown credit accepted")
		}
		bad := journalPoster{service: f.service, pack: &countrypack.Pack{Currency: "XTS", FractionalDigits: -1}, clock: f.Clock}
		if err := bad.reverseAllocation(ctx, tx, allocationReversal{
			journal: postedJournal{}, resolved: &resolvedJournal{}, liabilityID: 1,
			accountID: accountID, taxType: "vat", component: "TAXLB",
			row: excessAllocation{id: 1, creditID: creditID, amount: 100},
		}); err == nil {
			t.Error("invalid money unit accepted in reversal")
		}
		if err := bad.reallocateReturnedCredit(ctx, tx, returnedCreditReallocation{
			journal: postedJournal{Reference: "JRN-X"}, resolved: &resolvedJournal{day: "2026-02-16"},
			accountID: accountID, taxType: "vat", creditID: creditID, minor: 100,
		}); err == nil {
			t.Error("invalid money unit accepted in reallocation")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestReleaseAllocationRuleFailureRollsBackReversal(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	f.deliverHandoff(t, f.Handoff(returnToAmend, 500_000))
	if err := f.pay(t, "PAID-FULL", 500_000); err != nil {
		t.Fatal(err)
	}
	rules := f.Pack.Accounting.PostingRules
	f.Pack.Accounting.PostingRules = slices.DeleteFunc(slices.Clone(rules), func(r countrypack.PostingRule) bool {
		return r.Kind == allocationReversalKind
	})
	cancel := f.amendment(cancelCause, 500_000, 0)
	err := f.receiver().SendEvent(t.Context(), handoffDestination, requestedEvent(t, cancel))
	if !errors.Is(err, countrypack.ErrMissingPolicy) {
		t.Fatalf("cancel without allocation reversal rule = %v", err)
	}
	var unchanged bool
	err = f.store.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM ledger_journal)=2
		AND l.settlement='settled' AND coalesce(b.debit_minor-b.credit_minor,0)=0
		AND NOT EXISTS (SELECT FROM allocation WHERE reverses_allocation_id IS NOT NULL)
		AND NOT EXISTS (SELECT FROM instruction WHERE reference=$1)
		FROM liability l LEFT JOIN liability_balance b ON b.liability_id=l.id AND b.component='TAXLB'`,
		cancel[handoffReferenceField]).Scan(&unchanged)
	if err != nil || !unchanged {
		t.Fatalf("rollback after missing rule = %t, %v", unchanged, err)
	}
	f.Pack.Accounting.PostingRules = rules
	f.deliverHandoff(t, cancel)
	f.checkTax(t, liabilityVoid, 0)
}

func TestReallocationRuleFailureRollsBackReversal(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	f.deliverHandoff(t, f.Handoff(returnToAmend, 500_000))
	if err := f.pay(t, "PAID-JAN", 500_000); err != nil {
		t.Fatal(err)
	}
	nextDebt := f.Handoff("NEXT", 1_000_000)
	nextDebt["period_start"], nextDebt["period_end"] = "2025-12-01", "2026-01-01"
	nextDebt["due_date"], nextDebt["statutory_due_date"] = "2026-01-15", "2026-01-15"
	f.post(t, nextDebt)
	rules := f.Pack.Accounting.PostingRules
	f.Pack.Accounting.PostingRules = slices.DeleteFunc(slices.Clone(rules), func(r countrypack.PostingRule) bool {
		return r.Kind == allocationKind
	})
	cancel := f.amendment(cancelCause, 500_000, 0)
	err := f.receiver().SendEvent(t.Context(), handoffDestination, requestedEvent(t, cancel))
	if !errors.Is(err, countrypack.ErrMissingPolicy) {
		t.Fatalf("cancel without allocation rule = %v", err)
	}
	var unchanged bool
	err = f.store.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM ledger_journal)=3
		AND NOT EXISTS (SELECT FROM allocation WHERE reverses_allocation_id IS NOT NULL)
		AND NOT EXISTS (SELECT FROM instruction WHERE reference=$1)
		AND (SELECT array_agg(l.settlement ORDER BY l.id) FROM liability l)=ARRAY['settled','open']::text[]`,
		cancel[handoffReferenceField]).Scan(&unchanged)
	if err != nil || !unchanged {
		t.Fatalf("rollback after reallocation failure = %t, %v", unchanged, err)
	}
	f.Pack.Accounting.PostingRules = rules
	f.deliverHandoff(t, cancel)
	var states string
	err = f.store.QueryRow(t.Context(), `SELECT string_agg(l.liability_reference||':'||l.settlement, ',' ORDER BY l.id) FROM liability l`).
		Scan(&states)
	if err != nil || states != "LIAB-1:void,LIAB-2:part_settled" {
		t.Fatalf("retry after rule restored = %q, %v", states, err)
	}
}
