package accounting

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const refundReference = "REF-41"

type refundReplies struct {
	reserved []RefundReserved
	ready    []RefundReady
	returned []RefundJournal
	credited []RefundInterestCredited
	offsets  []RefundOffsetApplied
	applied  []InstructionApplied
	refused  []InstructionRefused
}

func (r *refundReplies) receiver(f *Requests) RefundReservations {
	return RefundReservations{Store: f.store, Pack: f.pack, Clock: f.clock,
		PublishReserved: func(_ context.Context, _ pgx.Tx, _ string, _ time.Time, reply RefundReserved) error {
			r.reserved = append(r.reserved, reply)
			return nil
		},
		PublishReady: func(_ context.Context, _ pgx.Tx, _ string, _ time.Time, reply RefundReady) error {
			r.ready = append(r.ready, reply)
			return nil
		},
		PublishReturned: func(_ context.Context, _ pgx.Tx, _ string, _ time.Time, reply RefundJournal) error {
			r.returned = append(r.returned, reply)
			return nil
		},
		PublishInterest: func(_ context.Context, _ pgx.Tx, _ string, _ time.Time, reply RefundInterestCredited) error {
			r.credited = append(r.credited, reply)
			return nil
		},
		PublishOffset: func(_ context.Context, _ pgx.Tx, _ string, _ time.Time, reply RefundOffsetApplied) error {
			r.offsets = append(r.offsets, reply)
			return nil
		},
		PublishApplied: func(_ context.Context, _ pgx.Tx, _ time.Time, reply InstructionApplied) error {
			r.applied = append(r.applied, reply)
			return nil
		},
		PublishRefusal: func(_ context.Context, _ pgx.Tx, _ string, _ time.Time, reply InstructionRefused) error {
			r.refused = append(r.refused, reply)
			return nil
		},
	}
}

func refundInput(account, amount string) *paymentcontract.RefundReservationRequested {
	return &paymentcontract.RefundReservationRequested{
		RefundAmount:     paymentcontract.RefundAmount{Refund: paymentcontract.Refund{RefundReference: refundReference}, Amount: amount},
		AccountReference: account,
	}
}

func (r *refundReplies) expectRefusal(t *testing.T, err error, reason string) {
	t.Helper()
	if err != nil || len(r.refused) != 1 || r.refused[0].Reason != reason || r.refused[0].Reference != refundReference {
		t.Fatalf("want refusal %s, got %+v, %v", reason, r.refused, err)
	}
	r.refused = nil
}

func TestRefundReservationRequiresDeliveryIdentity(t *testing.T) {
	t.Parallel()
	var s RefundReservations
	if err := s.Reserve(t.Context(), "", refundInput("ACC-1", "1")); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("reservation without event ID = %v", err)
	}
	if err := s.Return(t.Context(), nil, "cancel", refundCancelled, " "); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("cancellation without a reference = %v", err)
	}
}

func TestRefundReservationLocksJournalUntilCancellation(t *testing.T) {
	t.Parallel()
	f, p, route := adjustmentSetup(t)
	ctx := t.Context()
	const full = "5000.00"
	amount, err := p.pack.Money(full)
	if err != nil {
		t.Fatal(err)
	}
	p.amount = amount
	if _, err := p.post(ctx, p.payment()); err != nil {
		t.Fatal(err)
	}
	var replies refundReplies
	s := replies.receiver(f.service)
	input := refundInput(p.account.Reference, full)
	balance := reservationFixture{postingFixture: p}
	replies.expectRefusal(t, s.Reserve(ctx, "excess", refundInput(p.account.Reference, "5000.01")), insufficientReason)
	balance.checkBalance(t, p.clock.Now(), 0, 500000)

	p.raceTransactions(t, func(ctx context.Context, tx pgx.Tx, i int) error {
		return s.applyReservation(ctx, tx, []string{"reserve", "replay"}[i], input)
	})
	if len(replies.reserved) != 1 || replies.reserved[0].Amount != full || len(replies.refused) != 0 {
		t.Fatalf("refund replies = %+v", replies)
	}
	balance.checkBalance(t, p.clock.Now(), 500000, 0)
	replies.expectRefusal(t, s.Reserve(ctx, "changed", refundInput(p.account.Reference, "2")), "instruction_reference_conflict")
	draft := adjustmentDraft(t, f, route, acctest.New(t).OfficerRequest("LIAB-42", 1000))
	path := RequestsPath + draft.Reference
	f.call(t, f.maker, path+submitPath, revOne, 409, string(domain.ReasonJournalLockActive))

	if err := s.Return(ctx, p.service, "cancel", refundCancelled, refundReference); err != nil {
		t.Fatal(err)
	}
	balance.checkBalance(t, p.clock.Now(), 0, 500000)
	if len(replies.applied) != 1 || replies.applied[0].Message != refundCancelled ||
		replies.applied[0].Reference != refundReference || replies.applied[0].Subject != refundReference ||
		replies.applied[0].Schema() != domain.VersionOne(SchemaInstructionApplied) {
		t.Fatalf("applied after cancellation = %+v", replies.applied)
	}
	f.submitVoucher(t, path, revOne, firstVoucher)
	if err := s.Return(ctx, p.service, "cancel-again", refundCancelled, refundReference); err != nil {
		t.Fatal(err)
	}
	if len(replies.applied) != 1 {
		t.Fatalf("repeat cancellation published again: %+v", replies.applied)
	}
	if err := s.Reserve(ctx, "late", input); err != nil {
		t.Fatal(err)
	}
	if len(replies.reserved) != 1 || len(replies.refused) != 0 {
		t.Fatalf("late replies = %+v", replies)
	}
	input.RefundReference = "REF-42"
	if err := s.Reserve(ctx, "locked", input); err != nil || len(replies.refused) != 1 || replies.refused[0].Reason != string(domain.ReasonJournalLockActive) {
		t.Fatalf("reservation with open officer journal = %+v, %v", replies, err)
	}
	balance.checkBalance(t, p.clock.Now(), 0, 500000)
}

func TestRefundReservationRefusalsAndPublicationRollback(t *testing.T) {
	t.Parallel()
	f, p := creditReallocationSetup(t)
	ctx := t.Context()
	held := p.Handoff("HELD", -6000)
	held[refundFlag] = true
	p.post(t, held)
	p.post(t, p.Handoff("FREE", -4000))
	account, _ := accountByRegistration(t, p, p.Registration)
	var replies refundReplies
	s := replies.receiver(f.service)
	replies.expectRefusal(t, s.Return(ctx, p.service, "unknown", refundCancelled, refundReference), "reservation_unknown")
	replies.expectRefusal(t, s.Reserve(ctx, "invalid", refundInput(account, "1.001")), "amount_scale_invalid")
	replies.expectRefusal(t, s.Reserve(ctx, "missing", refundInput("missing", "10")), "account_unknown")
	replies.expectRefusal(t, s.Reserve(ctx, "held", refundInput(account, "41")), "refund_hold_active")

	unavailable := s
	unavailable.PublishReserved = func(context.Context, pgx.Tx, string, time.Time, RefundReserved) error { return domain.ErrUnavailable }
	input := refundInput(account, "35")
	if err := unavailable.Reserve(ctx, "retry", input); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("outbox failure = %v", err)
	}
	var clean bool
	err := p.store.QueryRow(ctx, `SELECT NOT EXISTS (SELECT FROM credit_reservation)
		AND NOT EXISTS (SELECT FROM request) AND (SELECT count(*) FROM instruction_refusal)=4`).Scan(&clean)
	if err != nil || !clean {
		t.Fatalf("failed reservation left state or lost refusals: %v, %v", clean, err)
	}
	if err := s.Reserve(ctx, "retry", input); err != nil || len(replies.reserved) != 1 {
		t.Fatalf("reservation from unrestricted credit = %+v, %v", replies, err)
	}
}
