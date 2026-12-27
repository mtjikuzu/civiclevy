package accounting

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// JL41 returns only the residual. Failure to publish leaves the payable open.
func TestFailedRefundRestoresNetCreditAndReleasesJournal(t *testing.T) {
	t.Parallel()
	f, p := creditReallocationSetup(t)
	p.post(t, p.Handoff(refundGrant, -20000_00))
	refundDebt(t, p, "DEBT", 7500_00)
	var replies refundReplies
	s := replies.receiver(f.service)
	// The assessment credit takes effect on its February 20 due date.
	s.Clock = clock.NewFixedClock(time.Date(2026, 2, 20, 12, 0, 0, 0, time.UTC))
	ctx := t.Context()
	approval := reserveForSetOff(t, p, s)
	replies.expectRefusal(t, s.Return(ctx, p.service, "early", refundFailed, refundReference), "reservation_unknown")
	if _, err := s.Approve(ctx, p.service, approvalEvent, approval); err != nil {
		t.Fatal(err)
	}
	ready := assertReady(t, replies, "12500.00", 1)
	replies.expectRefusal(t, s.Return(ctx, p.service, "unpaid", refundRecalled, refundReference), "reservation_unknown")
	// Never reverse an entry from a different currency.
	broken := s
	other := *s.Pack
	other.Currency = "other"
	broken.Pack = &other
	if err := broken.Return(ctx, p.service, "wrong-currency", refundFailed, refundReference); err == nil {
		t.Fatal("returned a payable without its original journal")
	}
	broken.Pack = s.Pack
	broken.PublishReturned = func(context.Context, pgx.Tx, string, time.Time, RefundJournal) error {
		return domain.ErrUnavailable
	}
	if err := broken.Return(ctx, p.service, "failed", refundFailed, refundReference); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("outbox failure = %v", err)
	}
	assertUnpaid(t, p, ready)
	for range 2 {
		if err := s.Return(ctx, p.service, "failed", refundFailed, refundReference); err != nil {
			t.Fatal(err)
		}
	}
	if len(replies.returned) != 1 || len(replies.refused) != 0 {
		t.Fatalf("returns = %+v, refusals = %+v", replies.returned, replies.refused)
	}
	assertReturnedPayable(t, p, replies.returned[0], s.Clock.Now())
	replies.expectRefusal(t, s.Return(ctx, p.service, "late", refundCancelled, refundReference), "refund_already_returned")
}

func assertReturnedPayable(t *testing.T, p assessmentFixture, reply RefundJournal, cutoff time.Time) {
	t.Helper()
	ctx := t.Context()
	var ok bool
	err := p.store.QueryRow(ctx, `SELECT
		(SELECT state='returned' AND revision=2 FROM refund_payable WHERE refund_reference=$1) AND
		(SELECT count(*) FROM core.history_record WHERE target=$1 AND action='refund_payable_returned'
			AND previous_state='raised' AND next_state='returned' AND basis_reference=$2)=1 AND
		(SELECT count(*) FROM liability WHERE settlement='settled')=1 AND
		(SELECT count(*) FROM ledger_entry WHERE kind='set_off')=1 AND
		count(*)=2 AND bool_and(l.amount_minor=1250000) AND
		count(*) FILTER (WHERE l.side='debit' AND l.ledger_account='2300')=1 AND
		count(*) FILTER (WHERE l.side='credit' AND l.credit_id IS NOT NULL AND l.ledger_account='2100')=1
		FROM ledger_entry e JOIN ledger_entry orig ON orig.id=e.reverses_entry_id
		JOIN ledger_journal j ON j.id=e.journal_id JOIN ledger_line l ON l.entry_id=e.id
		WHERE e.kind='refund_reversal' AND orig.kind='refund' AND orig.business_reference=$1 AND j.journal_reference=$2`,
		reply.RefundReference, reply.JournalReference).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("expected a linked return with the original set-off intact: %+v, %v", reply, err)
	}
	q := RefundableBalanceQuery{Store: p.store, Pack: p.Pack}
	b, err := q.RefundableBalance(ctx, p.Taxpayer, cutoff)
	if err != nil || b.RefundableNetCredit != "12500.00" {
		t.Fatalf("refundable balance = %+v, %v", b, err)
	}
	if open, err := openJournalRequest(ctx, p.store, p.Taxpayer, 0); err != nil || open != "" {
		t.Fatalf("open journal after return = %q, %v", open, err)
	}
}

func TestRefundReturnRejectsUnrelatedInstructions(t *testing.T) {
	t.Parallel()
	var s RefundReservations
	if err := s.Return(t.Context(), nil, "other", refundApproved, refundReference); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("approval routed as a return = %v", err)
	}
	if err := RefundReversalHandler().Handle(t.Context(), MovementInstruction{}); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("missing return = %v", err)
	}
}

func TestRefundReversalRejectsUnpairedLines(t *testing.T) {
	t.Parallel()
	var p refundResolution
	for _, lines := range [][]reversalLine{
		{{side: debitSide, amountMinor: 100}},
		{{side: debitSide, amountMinor: 100}, {side: creditSide, amountMinor: 99}},
	} {
		if _, err := p.reverseRefundEntry(refundLeg{lines: lines}); err == nil {
			t.Fatalf("reversed unpaired lines %v", lines)
		}
	}
}
