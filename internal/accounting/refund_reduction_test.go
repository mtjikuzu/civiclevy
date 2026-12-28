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
	expectReductionRefusal(t, &replies, reduceRefund(t, s, "equal", refundReference, "1000.00"),
		refundReference, refundReductionInvalid)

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
	p.post(t, p.Handoff("SECOND", -500_00))
	p.post(t, p.Handoff("THIRD", -1000_00))
	account, _ := accountByRegistration(t, p, p.Registration)
	var replies refundReplies
	s := replies.receiver(f.service)
	if err := s.Reserve(ctx, "reserve", refundInput(account, "2000.00")); err != nil {
		t.Fatal(err)
	}
	if err := reduceRefund(t, s, "reduce", refundReference, "500.00"); err != nil {
		t.Fatal(err)
	}
	assertLastReservationReply(t, replies.reserved, 2, "500.00", account)
	assertCreditTotals(t, p, 500_00, 1500_00)
	assertReservationAmounts(t, p, 500_00, 0, 1500_00)
	if err := reduceRefund(t, s, "reduce-further", refundReference, "100.00"); err != nil {
		t.Fatal(err)
	}
	assertLastReservationReply(t, replies.reserved, 3, "100.00", account)
	assertCreditTotals(t, p, 100_00, 1900_00)
	assertReservationAmounts(t, p, 100_00, 0, 1500_00)
	assertReverseReleaseOrder(t, p)
}

func assertReverseReleaseOrder(t *testing.T, p assessmentFixture) {
	t.Helper()
	var reversed bool
	err := p.store.QueryRow(t.Context(), `SELECT
		EXISTS (SELECT FROM credit_reservation cr JOIN credit c ON c.id=cr.credit_id
		 WHERE cr.reference=$1 AND cr.state='released' AND c.origin_reference LIKE 'SECOND/%') AND
		EXISTS (SELECT FROM credit_reservation cr JOIN credit c ON c.id=cr.credit_id
		 WHERE cr.reference=$1 AND cr.state='released' AND c.origin_reference LIKE 'THIRD/%') AND
		(SELECT cr.amount_minor FROM credit_reservation cr JOIN credit c ON c.id=cr.credit_id
		 WHERE cr.reference=$1 AND cr.state='active' AND c.origin_reference LIKE 'FIRST/%')=10000`,
		refundReference).Scan(&reversed)
	if err != nil || !reversed {
		t.Fatalf("reduction did not release the last reservations first: %v", err)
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
	releaseReducedReservation(t, p)
	expectReductionRefusal(t, &replies, reduceRefund(t, s, "empty", refundReference, "600.00"),
		refundReference, "reservation_unknown")
	root := refundRootReference(t, p, refundReference)
	if _, err := p.store.Exec(ctx, `UPDATE request
		SET payload = jsonb_set(payload, '{account_reference}', '"missing"')
		WHERE request_reference=$1`, root); err != nil {
		t.Fatal(err)
	}
	if err := reduceRefund(t, s, "missing-account", refundReference, "600.00"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("reduction on a missing account = %v", err)
	}
}

func TestRefundReservationReductionRefusesCancelledRefund(t *testing.T) {
	t.Parallel()
	f, p := creditReallocationSetup(t)
	ctx := t.Context()
	p.post(t, p.Handoff("REFUND-CANCELLED", -1000_00))
	account, _ := accountByRegistration(t, p, p.Registration)
	var replies refundReplies
	s := replies.receiver(f.service)
	if err := s.Reserve(ctx, "reserve", refundInput(account, "1000.00")); err != nil {
		t.Fatal(err)
	}
	if err := s.Return(ctx, p.service, "cancel", refundCancelled, refundReference); err != nil {
		t.Fatal(err)
	}
	expectReductionRefusal(t, &replies, reduceRefund(t, s, "cancelled", refundReference, "600.00"),
		refundReference, "reservation_unknown")
}

func TestRefundReservationReductionReportsQueryAndWriteFailures(t *testing.T) {
	t.Parallel()
	f, p := creditReallocationSetup(t)
	ctx := t.Context()
	p.post(t, p.Handoff("REFUND-ERRORS", -1000_00))
	account, _ := accountByRegistration(t, p, p.Registration)
	var replies refundReplies
	s := replies.receiver(f.service)
	if err := s.Reserve(ctx, "reserve", refundInput(account, "1000.00")); err != nil {
		t.Fatal(err)
	}
	checkCancelledReductionQueries(t, s, p, account)
	checkStaleReductionWrites(t, s, p, account)
}

func TestCreditReservationReductionRejectsNonLowerAmount(t *testing.T) {
	t.Parallel()
	var s CreditReservations
	r := creditReservation{ReservationResult: ReservationResult{ID: 1, Revision: 1}, amount: 100}
	for _, next := range []int64{0, 100, 200} {
		if err := s.reduce(t.Context(), nil, r, next, time.Time{}); !errors.Is(err, domain.ErrInvalid) {
			t.Fatalf("reducing %d to %d = %v", r.amount, next, err)
		}
	}
}

func releaseReducedReservation(t *testing.T, p assessmentFixture) {
	t.Helper()
	ctx := t.Context()
	err := p.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var id int64
		if err := tx.QueryRow(ctx, `SELECT id FROM credit_reservation WHERE reference=$1 AND state='active'`,
			refundReference).Scan(&id); err != nil {
			return err
		}
		return (CreditReservations{Clock: p.Clock, Actor: paymentcontract.Source}).Release(ctx, tx, id, 1)
	})
	if err != nil {
		t.Fatal(err)
	}
}

type cancelledQuery func(context.Context, context.Context, pgx.Tx) error

func expectCancelledReduction(t *testing.T, p assessmentFixture, label string, run cancelledQuery) {
	t.Helper()
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	err := p.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return run(ctx, cancelled, tx)
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("%s = %v", label, err)
	}
}

func checkCancelledReductionQueries(t *testing.T, s RefundReservations, p assessmentFixture, account string) {
	t.Helper()
	expectCancelledReduction(t, p, "cancelled reservation lock", cancelledApplyReduction(s))
	expectCancelledReduction(t, p, "cancelled plan query", cancelledPlanReduction(s))
	expectCancelledReduction(t, p, "cancelled current amount query", cancelledCurrentAmountReduction())
	expectCancelledReduction(t, p, "cancelled plan write", cancelledApplyReductionPlan(s, p, account))
	for _, difference := range []int64{1000_00, 500_00} {
		expectCancelledReduction(t, p, "cancelled reservation release", cancelledReleaseDifference(p, account, difference))
	}
}

func cancelledApplyReduction(s RefundReservations) cancelledQuery {
	return func(_, cancelled context.Context, tx pgx.Tx) error {
		return s.applyReduction(cancelled, tx, "locked", reductionInput(refundReference, "600.00"))
	}
}

func cancelledPlanReduction(s RefundReservations) cancelledQuery {
	return func(ctx, cancelled context.Context, tx pgx.Tx) error {
		root, err := lockRefund(ctx, tx, refundReference)
		if err != nil {
			return err
		}
		_, err = s.planReduction(cancelled, tx, refundReference, root, 600_00)
		return err
	}
}

func cancelledCurrentAmountReduction() cancelledQuery {
	return func(ctx, cancelled context.Context, tx pgx.Tx) error {
		root, err := lockRefund(ctx, tx, refundReference)
		if err != nil {
			return err
		}
		_, err = currentAmountReduction(cancelled, tx, root.id, 1000_00, reductionPlan{total: 1000_00})
		return err
	}
}

func cancelledApplyReductionPlan(s RefundReservations, p assessmentFixture, account string) cancelledQuery {
	return func(ctx, cancelled context.Context, tx pgx.Tx) error {
		root, err := lockRefund(ctx, tx, refundReference)
		if err != nil {
			return err
		}
		parts, err := activeRefundParts(ctx, tx, refundReference, account)
		if err != nil {
			return err
		}
		return s.applyReductionPlan(cancelled, tx, root, reductionPlan{parts: parts, total: parts[0].amount},
			parts[0].amount-1, "apply", p.Clock.Now())
	}
}

func cancelledReleaseDifference(p assessmentFixture, account string, difference int64) cancelledQuery {
	return func(ctx, cancelled context.Context, tx pgx.Tx) error {
		parts, err := activeRefundParts(ctx, tx, refundReference, account)
		if err != nil {
			return err
		}
		reservations := CreditReservations{Clock: p.Clock, Actor: paymentcontract.Source}
		return releaseReservationDifference(cancelled, tx, reservations, parts, difference)
	}
}

func checkStaleReductionWrites(t *testing.T, s RefundReservations, p assessmentFixture, account string) {
	t.Helper()
	err := p.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		root, err := lockRefund(ctx, tx, refundReference)
		if err != nil {
			return err
		}
		parts, err := activeRefundParts(ctx, tx, refundReference, account)
		if err != nil {
			return err
		}
		root.revision++
		return s.applyReductionPlan(ctx, tx, root, reductionPlan{parts: parts, total: parts[0].amount},
			parts[0].amount-1, "stale", p.Clock.Now())
	})
	if err == nil {
		t.Fatal("stale refund request revision accepted")
	}
	err = p.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		parts, err := activeRefundParts(ctx, tx, refundReference, account)
		if err != nil {
			return err
		}
		stale := parts[0].creditReservation
		stale.Revision++
		return stale.reduceAmount(ctx, tx, stale.amount-1)
	})
	if !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("stale reservation revision = %v", err)
	}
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
