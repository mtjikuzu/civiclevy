package accounting

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func latePaymentCharges(t *testing.T, f assessmentFixture) *Service {
	t.Helper()
	s, err := NewService(func(kind string) bool {
		_, err := f.Pack.ResolvePostingRule(countrypack.PostingKey{Kind: kind}, f.Pack.ValidFrom)
		return err == nil
	}, ChargeHandlers(f.Pack, f.Clock)...)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func bringLatePaymentPenalty(t *testing.T, f assessmentFixture, charges *Service, day string) int64 {
	t.Helper()
	var id int64
	err := f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		id, err = charges.BringLatePaymentPenaltyUpToDate(ctx, tx, f.Pack, timelineLiability, day, f.Clock.Now(), 0)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func latePaymentAssessment(t *testing.T, f assessmentFixture, reference, due string) {
	t.Helper()
	payload := f.Handoff(reference, 1_000_000)
	payload["due_date"], payload["statutory_due_date"] = due, due
	f.post(t, payload)
}

func TestLatePaymentPenaltyPostsOncePerMonthBegunUnpaid(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	charges := latePaymentCharges(t, f)
	latePaymentAssessment(t, f, "LATE-1", "2026-02-01")
	first := bringLatePaymentPenalty(t, f, charges, "2026-02-02")
	if first == 0 {
		t.Fatal("first bring-up posted nothing")
	}
	var ok bool
	err := f.store.QueryRow(t.Context(), `SELECT c.basis_minor=1000000 AND c.due_minor=100000
		AND c.posted_minor=100000 AND NOT c.capped
		AND c.covers_from='2026-02-01' AND c.covers_to='2026-02-02'
		AND e.kind='late_payment_penalty' AND e.source='urn:civiclevy:accounting'
		AND e.effective_on='2026-02-02' AND l.amount_minor=100000 AND l.component='LPPEN'
		AND l.side='debit' AND l.liability_id=li.id
		FROM charge c JOIN ledger_entry e ON e.id=c.entry_id
		JOIN ledger_line l ON l.entry_id=e.id JOIN liability li ON li.id=c.liability_id
		WHERE c.entry_id=$1 AND li.liability_reference='LIAB-1'`, first).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("late payment charge = %v, %v", ok, err)
	}
	if second := bringLatePaymentPenalty(t, f, charges, "2026-02-02"); second != 0 {
		t.Fatalf("second bring-up posted %d", second)
	}
	err = f.store.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM ledger_entry WHERE kind='late_payment_penalty')=1
		AND (SELECT count(*) FROM charge WHERE component='LPPEN')=1`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("single penalty posting = %v, %v", ok, err)
	}
	checkLiabilityProjection(t, f.store)
}

func TestLatePaymentPenaltyStopsWhenTaxPaidBeforeNextMonth(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	charges := latePaymentCharges(t, f)
	latePaymentAssessment(t, f, "LATE-2", "2026-01-01")
	if id := bringLatePaymentPenalty(t, f, charges, "2026-01-02"); id == 0 {
		t.Fatal("first month penalty did not post")
	}
	f.payValue(t, "LATE-2-PAY", "2026-01-31", 1_100_000)
	if id := bringLatePaymentPenalty(t, f, charges, "2026-02-15"); id != 0 {
		t.Fatalf("second month posted %d after full payment", id)
	}
	var ok bool
	err := f.store.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM ledger_entry WHERE kind='late_payment_penalty')=1
		AND (SELECT count(*) FROM charge WHERE component='LPPEN')=1
		AND (SELECT sum(posted_minor) FROM charge WHERE component='LPPEN')=100000`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("no second month penalty = %v, %v", ok, err)
	}
}

func TestLatePaymentPenaltyStopsAtCap(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	charges := latePaymentCharges(t, f)
	latePaymentAssessment(t, f, "LATE-3", "2026-01-01")
	atCap := bringLatePaymentPenalty(t, f, charges, "2026-10-01")
	if atCap == 0 {
		t.Fatal("penalty up to cap did not post")
	}
	if id := bringLatePaymentPenalty(t, f, charges, "2026-11-01"); id != 0 {
		t.Fatalf("month past cap posted %d", id)
	}
	var ok bool
	err := f.store.QueryRow(t.Context(), `SELECT c.due_minor=1000000 AND c.posted_minor=1000000
		AND c.capped AND c.covers_to='2026-10-01'
		AND (SELECT count(*) FROM charge WHERE component='LPPEN')=1
		FROM charge c WHERE c.entry_id=$1`, atCap).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("capped charge row = %v, %v", ok, err)
	}
}

func TestLatePaymentPenaltyRestatesAfterBackdatedPayment(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	charges := latePaymentCharges(t, f)
	latePaymentAssessment(t, f, "LATE-4", "2026-01-01")
	first := bringLatePaymentPenalty(t, f, charges, "2026-02-10")
	f.payValue(t, "LATE-4-PAY", "2026-01-01", 1_200_000)
	second := bringLatePaymentPenalty(t, f, charges, "2026-02-10")
	if first == 0 || second == 0 || second == first {
		t.Fatalf("reversal = %d, first = %d", second, first)
	}
	var ok bool
	err := f.store.QueryRow(t.Context(), `SELECT e.kind='late_payment_penalty_reversal'
		AND l.amount_minor=200000 AND l.side='credit' AND l.component='LPPEN'
		AND c.posted_minor=-200000 AND c.due_minor=0
		FROM ledger_entry e JOIN charge c ON c.entry_id=e.id
		JOIN ledger_line l ON l.entry_id=e.id WHERE e.id=$1 AND l.side='credit'`, second).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("penalty reversal = %v, %v", ok, err)
	}
}

func TestLatePaymentPenaltySkipsHoldStoppedMonth(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	charges := latePaymentCharges(t, f)
	latePaymentAssessment(t, f, "LATE-HOLD", "2026-01-01")
	insertTimelineHold(t, f, timelineHoldSpec{
		reference: "STOP-PENALTY", kind: "dispute", penalty: true,
		from: "2026-02-01T00:00:00Z", state: "active",
	})
	if id := bringLatePaymentPenalty(t, f, charges, "2026-02-15"); id == 0 {
		t.Fatal("January penalty did not post")
	}
	var ok bool
	err := f.store.QueryRow(t.Context(), `SELECT sum(posted_minor)=100000
		FROM charge WHERE component='LPPEN'`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("held month charged = %v, %v", ok, err)
	}
}

func TestLatePaymentPenaltyRefusesMissingPackAndEmptyTimeline(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	charges := latePaymentCharges(t, f)
	timeline := PrincipalTimeline{{From: "2026-02-01", Unpaid: chargeMoney(t, f.Pack, 100)}}
	if _, err := LatePaymentPenalty(nil, timeline, "2026-02-02"); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("nil pack = %v", err)
	}
	if _, err := LatePaymentPenalty(f.Pack, nil, "2026-02-02"); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("empty timeline = %v", err)
	}
	pack := *f.Pack
	pack.Accounting.Penalties = slices.DeleteFunc(slices.Clone(f.Pack.Accounting.Penalties),
		func(policy countrypack.PenaltyPolicy) bool { return policy.Kind == latePaymentPenaltyKind })
	if _, err := LatePaymentPenalty(&pack, timeline, "2026-02-02"); !errors.Is(err, countrypack.ErrMissingPolicy) {
		t.Fatalf("missing policy = %v", err)
	}
	latePaymentAssessment(t, f, "LATE-ERR", "2026-02-01")
	if id := bringLatePaymentPenalty(t, f, charges, "2026-01-31"); id != 0 {
		t.Fatalf("penalty before due date = %d", id)
	}
	err := f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := charges.BringLatePaymentPenaltyUpToDate(ctx, tx, f.Pack, timelineLiability, "not-a-day", f.Clock.Now(), 0)
		return err
	})
	if err == nil {
		t.Fatal("invalid day accepted")
	}
	err = f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := charges.BringLatePaymentPenaltyUpToDate(ctx, tx, f.Pack, "LIAB-MISSING", "2026-02-02", f.Clock.Now(), 0)
		return err
	})
	if !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing liability = %v", err)
	}
	err = f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO liability
			(account_id, origin, origin_reference, period_start, period_end, settlement)
			SELECT id, 'fee', 'no-due-date', '2026-01-01', '2026-02-01', 'open'
			FROM liability WHERE liability_reference='LIAB-1'`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	var reference string
	if err := f.store.QueryRow(t.Context(), `SELECT liability_reference FROM liability
		WHERE origin_reference='no-due-date'`).Scan(&reference); err != nil {
		t.Fatal(err)
	}
	err = f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var id int64
		id, err = charges.BringLatePaymentPenaltyUpToDate(ctx, tx, f.Pack, reference, "2026-02-02", f.Clock.Now(), 0)
		if id != 0 {
			t.Fatalf("liability without due date posted %d", id)
		}
		return err
	})
	if err != nil {
		t.Fatalf("liability without due date = %v", err)
	}
}
