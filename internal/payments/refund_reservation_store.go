package payments

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func openRefundVerification(ctx context.Context, tx pgx.Tx, c RefundClaim, at time.Time, eventID string) error {
	_, err := tx.Exec(ctx, `INSERT INTO payments.refund_verification
		(credit_reference,claim_reference,opened_at,refusal_event_id)
		VALUES ($1,$2,$3,NULLIF($4,'')) ON CONFLICT (credit_reference) WHERE state = 'open' DO NOTHING`,
		c.CreditReference, c.Reference, at, eventID)
	return err
}

func waitingRefund(ctx context.Context, tx pgx.Tx, credit string) (RefundClaim, error) {
	var ref string
	err := tx.QueryRow(ctx, `SELECT reference FROM payments.refund_claim
		WHERE credit_reference=$1 AND state='verifying' FOR UPDATE`, credit).Scan(&ref)
	if errors.Is(err, pgx.ErrNoRows) {
		return RefundClaim{}, nil
	}
	if err != nil {
		return RefundClaim{}, err
	}
	return loadRefundClaim(ctx, tx, ref)
}

func releaseVerification(ctx context.Context, tx pgx.Tx, credit string, at time.Time) error {
	_, err := tx.Exec(ctx, `UPDATE payments.refund_verification SET state='released',released_at=$2,revision=revision+1
		WHERE credit_reference=$1 AND state='open' AND revision=1`, credit, at)
	return err
}

func recordReservation(ctx context.Context, tx pgx.Tx, c RefundClaim, key string) error {
	tag, err := tx.Exec(ctx, `INSERT INTO payments.refund_reservation
		(claim_reference,claim_revision,instruction_id,requested_at)
		SELECT $1,$2,id,sent_at FROM payments.instruction
		WHERE source=$3 AND message=$4 AND reference=$5 AND state='sent'`,
		c.Reference, c.Revision, Source, reservationRequested, key)
	if err == nil && tag.RowsAffected() != 1 {
		return domain.ErrConflict
	}
	return err
}

// A redelivery of an earlier hold refusal cannot answer a later attempt.
func reservationInstructionKey(ctx context.Context, tx pgx.Tx, answer InstructionAnswer) (string, error) {
	var reference string
	err := tx.QueryRow(ctx, `SELECT i.reference FROM payments.refund_reservation r
		JOIN payments.instruction i ON i.id=r.instruction_id
		WHERE r.claim_reference=$1 AND NOT EXISTS (
			SELECT FROM payments.refund_verification WHERE refusal_event_id=$2)
		ORDER BY r.claim_revision DESC LIMIT 1`, answer.Reference, answer.EventID).Scan(&reference)
	if errors.Is(err, pgx.ErrNoRows) {
		return answer.Reference, nil
	}
	return reference, err
}

func updateRefundClaim(ctx context.Context, tx pgx.Tx, c RefundClaim) error {
	tag, err := tx.Exec(ctx, `UPDATE payments.refund_claim SET state=$2,credit_reference=NULLIF($3,''),
		refusal_reason=NULLIF($4,''),journal_lock_request=NULLIF($5,''),approved_by_system=$6,
		cancellation_pending=$7,revision=revision+1
		WHERE reference=$1 AND revision=$8`, c.Reference, c.State, c.CreditReference,
		c.RefusalReason, c.JournalLockRequest, c.ApprovedBySystem, c.cancellationPending, c.Revision-1)
	if err == nil && tag.RowsAffected() != 1 {
		return domain.ErrConflict
	}
	return err
}
