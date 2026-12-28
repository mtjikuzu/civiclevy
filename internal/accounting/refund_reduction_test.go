package accounting

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

func reductionInput(reference, amount string) *paymentcontract.RefundReservationReduced {
	return &paymentcontract.RefundReservationReduced{
		RefundAmount: paymentcontract.RefundAmount{
			Refund: paymentcontract.Refund{RefundReference: reference}, Amount: amount,
		},
	}
}

func reduceRefund(t *testing.T, s RefundReservations, event, reference, amount string) error {
	t.Helper()
	return s.Reduce(t.Context(), event, reductionInput(reference, amount))
}

func TestRefundReservationReductionKeepsLockAndAllowsLowerApproval(t *testing.T) {
	t.Parallel()
	f, p := creditReallocationSetup(t)
	ctx := t.Context()
	p.post(t, p.Handoff("REFUND-REDUCTION", -1000_00))
	account, _ := accountByRegistration(t, p, p.Registration)
	var replies refundReplies
	s := replies.receiver(f.service)
	if err := s.Reserve(ctx, "reserve", refundInput(account, "1000.00")); err != nil {
		t.Fatal(err)
	}
	root := refundRootReference(t, p, refundReference)
	assertRefundLockStands(t, p, root)
	expectReductionRefusal(t, &replies, reduceRefund(t, s, "scale", refundReference, "1.001"),
		refundReference, "amount_scale_invalid")

	if err := reduceRefund(t, s, "reduce", refundReference, "600.00"); err != nil {
		t.Fatal(err)
	}
	assertLastReservationReply(t, replies.reserved, 2, "600.00", account)
	assertCreditTotals(t, p, 600_00, 400_00)
	assertReservationAmounts(t, p, 600_00, 0, 0)
	assertRefundLockStands(t, p, root)

	if err := reduceRefund(t, s, "reduce-again", refundReference, "600.00"); err != nil {
		t.Fatal(err)
	}
	assertLastReservationReply(t, replies.reserved, 2, "600.00", account)
	assertCreditTotals(t, p, 600_00, 400_00)
	assertReservationAmounts(t, p, 600_00, 0, 0)
	assertReductionRecorded(t, p, refundReference, 1)

	expectReductionRefusal(t, &replies, reduceRefund(t, s, "higher", refundReference, "1200.00"),
		refundReference, refundReductionInvalid)
	assertCreditTotals(t, p, 600_00, 400_00)
	assertReservationAmounts(t, p, 600_00, 0, 0)
	expectReductionRefusal(t, &replies, reduceRefund(t, s, "zero", refundReference, "0"),
		refundReference, refundReductionInvalid)
	expectReductionRefusal(t, &replies, reduceRefund(t, s, "unknown", "REF-UNKNOWN", "10.00"),
		"REF-UNKNOWN", "reservation_unknown")

	approveForReductionTest(t, s, p, &replies, "approve-higher", "1000.00", "refund_amount_mismatch")
	assertCreditTotals(t, p, 600_00, 400_00)
	assertReservationAmounts(t, p, 600_00, 0, 0)
	approveForReductionTest(t, s, p, &replies, "approve", "600.00", "")
	assertRefundReadyAfterReduction(t, p, replies)
	assertReservationAmounts(t, p, 0, 600_00, 0)
	expectReductionRefusal(t, &replies, reduceRefund(t, s, "approved", refundReference, "500.00"),
		refundReference, refundReductionInvalid)
}

func TestRefundReservationReductionReleasesInReverseOrder(t *testing.T) {
	t.Parallel()
	f, p := creditReallocationSetup(t)
	ctx := t.Context()
	p.post(t, p.Handoff("FIRST", -500_00))
	p.post(t, p.Handoff("SECOND", -1500_00))
	account, _ := accountByRegistration(t, p, p.Registration)
	var replies refundReplies
	s := replies.receiver(f.service)
	if err := s.Reserve(ctx, "reserve", refundInput(account, "2000.00")); err != nil {
		t.Fatal(err)
	}
	if err := reduceRefund(t, s, "reduce", refundReference, "400.00"); err != nil {
		t.Fatal(err)
	}
	assertLastReservationReply(t, replies.reserved, 2, "400.00", account)
	assertCreditTotals(t, p, 400_00, 1600_00)
	assertReservationAmounts(t, p, 400_00, 0, 1500_00)
	var reversed bool
	err := p.store.QueryRow(ctx, `SELECT
		EXISTS (SELECT FROM credit_reservation cr JOIN credit c ON c.id=cr.credit_id
		 WHERE cr.reference=$1 AND cr.state='released' AND c.origin_reference LIKE 'SECOND/%') AND
		(SELECT cr.amount_minor FROM credit_reservation cr JOIN credit c ON c.id=cr.credit_id
		 WHERE cr.reference=$1 AND cr.state='active' AND c.origin_reference LIKE 'FIRST/%')=40000`,
		refundReference).Scan(&reversed)
	if err != nil || !reversed {
		t.Fatalf("reduction did not release the last reservation first: %v", err)
	}
}

func TestRefundReservationReductionRequiresDeliveryIdentity(t *testing.T) {
	t.Parallel()
	var s RefundReservations
	if err := s.Reduce(t.Context(), "", reductionInput(refundReference, "10.00")); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("reduction without event ID = %v", err)
	}
	if err := s.Reduce(t.Context(), "event", nil); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("reduction without payload = %v", err)
	}
	if err := s.Reduce(t.Context(), "event", reductionInput(refundReference, "-1")); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("reduction with an invalid amount = %v", err)
	}
}

func TestRefundReservationReductionRollsBackFailedAnswer(t *testing.T) {
	t.Parallel()
	f, p := creditReallocationSetup(t)
	p.post(t, p.Handoff("REFUND-ROLLBACK", -1000_00))
	account, _ := accountByRegistration(t, p, p.Registration)
	var replies refundReplies
	s := replies.receiver(f.service)
	ctx := t.Context()
	if err := s.Reserve(ctx, "reserve", refundInput(account, "1000.00")); err != nil {
		t.Fatal(err)
	}
	s.PublishReserved = func(context.Context, pgx.Tx, string, time.Time, RefundReserved) error {
		return domain.ErrUnavailable
	}
	if err := s.Reduce(ctx, "reduce", reductionInput(refundReference, "600.00")); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("outbox failure = %v", err)
	}
	assertCreditTotals(t, p, 1000_00, 0)
	assertReservationAmounts(t, p, 1000_00, 0, 0)
	assertReductionRecorded(t, p, refundReference, 0)
}

func approveForReductionTest(t *testing.T, s RefundReservations, p assessmentFixture, replies *refundReplies,
	event, amount, wantRefusal string,
) {
	t.Helper()
	in := &paymentcontract.RefundAmount{
		Refund: paymentcontract.Refund{RefundReference: refundReference}, Amount: amount,
	}
	_, err := s.Approve(t.Context(), p.service, event, in)
	if wantRefusal != "" {
		replies.expectRefusal(t, err, wantRefusal)
		return
	}
	if err != nil {
		t.Fatalf("approval for %s = %v", amount, err)
	}
}

func refundRootReference(t *testing.T, p assessmentFixture, reference string) string {
	t.Helper()
	var root string
	err := p.store.QueryRow(t.Context(), `SELECT request_reference FROM request
		WHERE kind=$1 AND parent_request_id IS NULL AND payload->>'refund_reference'=$2`,
		refundKind, reference).Scan(&root)
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func assertRefundLockStands(t *testing.T, p assessmentFixture, root string) {
	t.Helper()
	open, err := openJournalRequest(t.Context(), p.store, p.Taxpayer, 0)
	if err != nil || open != root {
		t.Fatalf("journal lock = %q, %v; want %q", open, err, root)
	}
}

func assertLastReservationReply(t *testing.T, replies []RefundReserved, wantLen int, amount, account string) {
	t.Helper()
	if len(replies) != wantLen {
		t.Fatalf("refund_reserved replies = %d, want %d: %+v", len(replies), wantLen, replies)
	}
	last := replies[wantLen-1]
	if last.RefundReference != refundReference || last.AccountReference != account || last.Amount != amount ||
		last.Schema() != domain.VersionOne("RefundReserved") {
		t.Fatalf("last refund_reserved = %+v", last)
	}
}

func assertCreditTotals(t *testing.T, p assessmentFixture, reserved, available int64) {
	t.Helper()
	var gotReserved, gotAvailable int64
	err := p.store.QueryRow(t.Context(), `SELECT sum(reserved_minor),sum(available_minor) FROM credit_balance`).
		Scan(&gotReserved, &gotAvailable)
	if err != nil || gotReserved != reserved || gotAvailable != available {
		t.Fatalf("credit totals = %d/%d, want %d/%d: %v", gotReserved, gotAvailable, reserved, available, err)
	}
}

func assertReservationAmounts(t *testing.T, p assessmentFixture, active, consumed, released int64) {
	t.Helper()
	var got [3]int64
	err := p.store.QueryRow(t.Context(), `SELECT
		coalesce(sum(amount_minor) FILTER (WHERE state='active'),0),
		coalesce(sum(amount_minor) FILTER (WHERE state='consumed'),0),
		coalesce(sum(amount_minor) FILTER (WHERE state='released'),0)
		FROM credit_reservation WHERE reference=$1`, refundReference).Scan(&got[0], &got[1], &got[2])
	if err != nil || got[0] != active || got[1] != consumed || got[2] != released {
		t.Fatalf("reservation amounts = %v, want [%d %d %d]: %v", got, active, consumed, released, err)
	}
}

func assertReductionRecorded(t *testing.T, p assessmentFixture, reference string, want int) {
	t.Helper()
	var count int
	err := p.store.QueryRow(t.Context(), `SELECT count(*) FROM refund_reduction rd
		JOIN request r ON r.id=rd.refund_id WHERE r.payload->>'refund_reference'=$1`, reference).Scan(&count)
	if err != nil || count != want {
		t.Fatalf("refund_reduction rows = %d, want %d: %v", count, want, err)
	}
}

func assertRefundReadyAfterReduction(t *testing.T, p assessmentFixture, replies refundReplies) {
	t.Helper()
	if len(replies.ready) != 1 || replies.ready[0].RefundReference != refundReference ||
		replies.ready[0].NetResidual != "600.00" {
		t.Fatalf("refund_ready replies = %+v", replies.ready)
	}
	var payable int64
	err := p.store.QueryRow(t.Context(), `SELECT amount_minor FROM refund_payable WHERE refund_reference=$1`,
		refundReference).Scan(&payable)
	if err != nil || payable != 600_00 {
		t.Fatalf("refund payable = %d, %v", payable, err)
	}
}

func expectReductionRefusal(t *testing.T, replies *refundReplies, err error, reference, reason string) {
	t.Helper()
	if err != nil || len(replies.refused) != 1 || replies.refused[0].Reference != reference ||
		replies.refused[0].Reason != reason || replies.refused[0].Message != refundReductionAction {
		t.Fatalf("want refusal %s for %s, got %+v, %v", reason, reference, replies.refused, err)
	}
	replies.refused = nil
}
