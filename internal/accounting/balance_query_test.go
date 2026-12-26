package accounting

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
)

func (f postingFixture) balanceRequest() (BalanceQuery, AccountKey) {
	return BalanceQuery{Store: f.store, Pack: f.pack}, AccountKey{Registration: "reg-1", TaxType: "vat", Currency: f.pack.Currency}
}

func (f postingFixture) balanceAt(t *testing.T, cutoff time.Time) BalanceSnapshot {
	t.Helper()
	q, key := f.balanceRequest()
	b, err := q.Balance(t.Context(), key, cutoff)
	if err != nil || b.Reference != f.account.Reference || b.Registration != key.Registration ||
		b.TaxType != key.TaxType || b.Currency != key.Currency || !b.Cutoff.Equal(cutoff) {
		t.Fatalf("balance at %v = %+v, %v", cutoff, b, err)
	}
	return b
}

func TestBalanceEmptyAccountAndRecordingCutoff(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	at := f.clock.Now()
	before := at.Add(-time.Microsecond)
	zero := f.balanceAt(t, before)
	if zero.Revision != 0 || zero.Kind != "none" || zero.Amount != "0.00" || zero.Debit != zero.Amount ||
		zero.Credit != zero.Amount || zero.ReservedCredit != zero.Amount || zero.AvailableCredit != zero.Amount || zero.Unpaid {
		t.Fatalf("empty account = %+v", zero)
	}
	if _, err := f.post(t.Context(), f.payment()); err != nil {
		t.Fatal(err)
	}
	if got := f.balanceAt(t, before); got != zero {
		t.Fatalf("later recording changed historical zero: %+v", got)
	}
	b := f.balanceAt(t, at)
	if b.Revision != 1 || b.Kind != "credit" || b.Amount != f.amount.String() || b.Credit != b.Amount ||
		b.AvailableCredit != b.Amount || b.Unpaid || b.PaymentNoticeDate != "" {
		t.Fatalf("inclusive credit = %+v", b)
	}
}

func TestBalanceNoticeUsesFirstRecordingDayOfOldestOverdueOpenDebit(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	// The pack's January 20 starts two hours before midnight UTC.
	raised := time.Date(2026, 1, 19, 23, 30, 0, 0, time.UTC)
	f.clock = clock.NewFixedClock(raised)
	if _, err := f.post(ctx, f.entry("first")); err != nil {
		t.Fatal(err)
	}
	if b := f.balanceAt(t, raised); b.Revision != 1 || b.Kind != "none" || b.Unpaid {
		t.Fatalf("recorded before the effective day = %+v", b)
	}
	due := raised.AddDate(0, 0, 5)
	if b := f.balanceAt(t, due); b.Unpaid || b.PaymentNoticeDate != "" || b.Revision != 1 {
		t.Fatalf("on due day = %+v", b)
	}
	f.clock = clock.NewFixedClock(due.AddDate(0, 0, 1))
	if _, err := f.post(ctx, f.entry("increase")); err != nil {
		t.Fatal(err)
	}
	cutoff := raised.AddDate(0, 0, 45)
	if _, err := f.store.Exec(ctx, `INSERT INTO liability_due_date
		(liability_id,due_on,statutory_due_on,cause,recorded_at)
		VALUES (42,'2026-04-01','2026-01-25','extension',$1)`, cutoff.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	b := f.balanceAt(t, cutoff)
	if !b.Unpaid || b.PaymentNoticeDate != "2026-01-20" || b.Kind != "debit" ||
		b.Revision != 2 || b.Debit != "24.68" || b.Amount != b.Debit {
		t.Fatalf("forty days overdue = %+v", b)
	}
	if b := f.balanceAt(t, cutoff.Add(time.Hour)); b.Unpaid || b.PaymentNoticeDate != "" {
		t.Fatalf("recorded extension = %+v", b)
	}
}

func TestBalanceUnavailableIsNotZero(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	q, key := f.balanceRequest()
	check := func(ctx context.Context, k AccountKey) {
		t.Helper()
		if b, err := q.Balance(ctx, k, f.clock.Now()); !errors.Is(err, ErrBalanceUnavailable) || b != (BalanceSnapshot{}) {
			t.Fatalf("unknown balance = %+v, %v", b, err)
		}
	}
	missing := key
	missing.TaxType = "other"
	check(t.Context(), missing)
	missing = key
	missing.Currency = "other"
	check(t.Context(), missing)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	check(ctx, key)
	q.Store = nil
	check(t.Context(), key)
}

// Install only the read contracts of the later jobs in this private clone.
// An allow-list of runtime grants catches accidental use of cached balances.
func TestBalanceRequiresCompleteJournalEvidence(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	if _, err := f.post(ctx, f.payment()); err != nil {
		t.Fatal(err)
	}
	f.balanceFixtureSQL(t, `
		CREATE TABLE accounting.import_progress (state text);
		CREATE TABLE IF NOT EXISTS accounting.credit_reservation (
			credit_id bigint, purpose text, reference text, amount_minor bigint, reserved_at timestamptz, ended_at timestamptz
		);
		INSERT INTO accounting.credit_reservation (credit_id,purpose,reference,amount_minor,reserved_at)
			VALUES (7,'refund','claim',300,'2026-02-02');
		CREATE TABLE accounting.recalculation (liability_id bigint, queued_at timestamptz, done_at timestamptz);
		CREATE TABLE accounting.plan_marker (account_id bigint, plan_reference text, state text, activated_on date);
		INSERT INTO accounting.import_progress VALUES ('running');
		INSERT INTO accounting.recalculation VALUES (42,'2026-01-30','2026-02-02');
		INSERT INTO accounting.plan_marker SELECT id,'PLAN-1','active','2026-02-01' FROM accounting.taxpayer_account;
		REVOKE SELECT ON ALL TABLES IN SCHEMA accounting FROM civiclevy_accounting_runtime;
		GRANT SELECT ON accounting.taxpayer_account, accounting.account_chain, accounting.ledger_journal,
			accounting.ledger_entry, accounting.ledger_line, accounting.liability, accounting.liability_due_date,
			accounting.credit, accounting.credit_reservation, accounting.import_progress, accounting.recalculation, accounting.plan_marker
			TO civiclevy_accounting_runtime;`)
	q, key := f.balanceRequest()
	queued := f.clock.Now()
	done := queued.AddDate(0, 0, 2)
	checkIncomplete := func(at time.Time) {
		t.Helper()
		b, err := q.Balance(ctx, key, at)
		if !errors.Is(err, ErrBalanceIncomplete) || b != (BalanceSnapshot{}) {
			t.Fatalf("unfinished evidence at %v = %+v, %v", at, b, err)
		}
	}
	checkIncomplete(done)
	f.balanceFixtureSQL(t, "UPDATE accounting.import_progress SET state='finished'")
	checkIncomplete(queued)
	if b := f.balanceAt(t, done); b.ActivePlan != "PLAN-1" || b.Credit != f.amount.String() || b.ReservedCredit != "3.00" || b.AvailableCredit != "9.34" {
		t.Fatalf("complete evidence = %+v", b)
	}
}

func (f postingFixture) balanceFixtureSQL(t *testing.T, sql string) {
	t.Helper()
	err := f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "RESET ROLE"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, sql); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "SET ROLE civiclevy_accounting_runtime")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}
