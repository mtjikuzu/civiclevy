package accounting

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

func TestRefundEntryReferencesSeparateApprovalFromDisbursement(t *testing.T) {
	t.Parallel()
	paid := refundEntryReference("refund_disbursed", refundReference)
	if paid == refundEntryReference("refund_approved", refundReference) || paid == refundEntryReference("refund_approved", paid) {
		t.Fatal("a refund approval can occupy the settlement key")
	}
}

// JL41 settles only the residual left by the cross-tax set-off.
func TestRefundDisbursementSettlesNetPayableOnce(t *testing.T) {
	t.Parallel()
	f, p := creditReallocationSetup(t)
	p.post(t, p.Handoff(refundGrant, -20000_00))
	refundDebt(t, p, "PAYE-DUE", 7500_00)
	var replies refundReplies
	s := replies.receiver(f.service)
	ctx := t.Context()
	approval := reserveForSetOff(t, p, s)
	paid := &paymentcontract.RefundDisbursed{RefundAmount: *approval, BankAccount: "refunds"}
	deliver := func(event string) error { return s.Disburse(ctx, p.service, event, paid) }
	if err := deliver(""); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("missing delivery ID = %v", err)
	}
	replies.expectRefusal(t, deliver("before-approval"), "reservation_unknown")
	if _, err := s.Approve(ctx, p.service, approvalEvent, approval); err != nil {
		t.Fatal(err)
	}
	ready := assertReady(t, replies, "12500.00", 1)
	paid.Amount = "12000.00"
	replies.expectRefusal(t, deliver("short"), "refund_amount_mismatch")
	assertUnpaid(t, p, ready)
	paid.Amount = "12500.001"
	replies.expectRefusal(t, deliver("extra-precision"), "amount_scale_invalid")
	paid.Amount, paid.BankAccount = ready.NetResidual, "collections"
	if err := deliver("wrong-bank"); !errors.Is(err, countrypack.ErrMissingPolicy) {
		t.Fatalf("non-refund bank = %v", err)
	}

	paid.BankAccount = "refunds"
	failed := errors.New("outbox unavailable")
	s.PublishSettled = func(context.Context, pgx.Tx, string, time.Time, RefundJournal) error { return failed }
	if err := deliver("paid"); !errors.Is(err, failed) {
		t.Fatalf("outbox failure = %v", err)
	}
	assertUnpaid(t, p, ready)

	var settled []RefundJournal
	s.PublishSettled = func(_ context.Context, _ pgx.Tx, _ string, _ time.Time, reply RefundJournal) error {
		settled = append(settled, reply)
		return nil
	}
	postingFixture{store: p.store}.raceTransactions(t, func(ctx context.Context, tx pgx.Tx, i int) error {
		return s.applyDisbursement(ctx, tx, p.service, []string{"paid", "retry"}[i], paid)
	})
	if len(settled) != 1 || settled[0].RefundReference != refundReference || len(replies.refused) != 0 {
		t.Fatalf("settled = %+v, refusals = %+v", settled, replies.refused)
	}
	paid.BankAccount = "other"
	replies.expectRefusal(t, deliver("changed"), "instruction_reference_conflict")
	checkSetOff(t, p, 0, 1)
	assertDisbursementJournal(t, p, settled[0].JournalReference)
	if open, err := openJournalRequest(ctx, p.store, p.Taxpayer, 0); err != nil || open != "" {
		t.Fatalf("open journal after settlement = %q, %v", open, err)
	}
	replies.expectRefusal(t, s.Return(ctx, p.service, "late-failure", refundFailed, refundReference), "reservation_unknown")
	if err := s.Return(ctx, p.service, "unclaimed", refundRecalled, refundReference); err != nil {
		t.Fatal(err)
	}
	replies.expectRefusal(t, s.Return(ctx, p.service, "again", refundRecalled, refundReference), "refund_already_returned")
	var returned bool
	err := p.store.QueryRow(ctx, `SELECT f.state='returned' AND f.revision=3 AND
		(SELECT count(*) FROM ledger_entry WHERE kind='refund_reversal')=2 AND
		(SELECT count(*) FROM liability WHERE settlement='settled')=1 AND
		(SELECT available_minor FROM credit_balance)=f.amount_minor
		FROM refund_payable f WHERE f.refund_reference=$1`, refundReference).Scan(&returned)
	if err != nil || !returned || len(replies.returned) != 1 {
		t.Fatalf("expected one recall with intact set-off, returns = %+v, %v", replies.returned, err)
	}
}

func assertUnpaid(t *testing.T, p assessmentFixture, ready RefundReady) {
	t.Helper()
	assertRefundPayable(t, p, ready)
	var count int
	if err := p.store.QueryRow(t.Context(), "SELECT count(*) FROM ledger_entry WHERE kind='refund'").Scan(&count); err != nil || count != 1 {
		t.Fatalf("expected only the payable posting, got %d entries, %v", count, err)
	}
}

func assertDisbursementJournal(t *testing.T, p assessmentFixture, journal string) {
	t.Helper()
	var ok bool
	err := p.store.QueryRow(t.Context(), `SELECT count(*)=2 AND
		bool_and(l.account_id IS NULL AND l.credit_id IS NULL AND l.amount_minor=1250000) AND
		count(*) FILTER (WHERE l.side='debit' AND l.ledger_account='2300')=1 AND
		count(*) FILTER (WHERE l.side='credit' AND l.ledger_account='1020' AND l.bank_account='refunds')=1 AND
		(SELECT count(*) FROM ledger_entry WHERE kind='refund')=2 AND
		(SELECT state='settled' AND revision=2 FROM refund_payable WHERE refund_reference=$1) AND
		(SELECT count(*) FROM core.history_record WHERE target=$1 AND action='refund_payable_settled'
			AND previous_state='raised' AND next_state='settled' AND basis_reference=$2)=1 AND
		(SELECT state='completed' AND revision=4 FROM request WHERE kind='refund')
		FROM ledger_journal j JOIN ledger_entry e ON e.journal_id=j.id JOIN ledger_line l ON l.entry_id=e.id
		WHERE j.journal_reference=$2 AND e.kind='refund' AND e.source=$3`, refundReference, journal, testPayments).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("expected one cash settlement and one release of the refund lock for %s: %v", journal, err)
	}
}
