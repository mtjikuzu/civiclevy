package payments

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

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

func recordReservation(ctx context.Context, tx pgx.Tx, c RefundClaim, id int64) error {
	tag, err := tx.Exec(ctx, `INSERT INTO payments.refund_reservation
		(claim_reference,claim_revision,instruction_id,requested_at,amount_minor)
		SELECT $1,$2,id,sent_at,$4 FROM payments.instruction
		WHERE id=$3 AND ((message=$5 AND state='sent') OR (message=$6 AND state='answered'))`,
		c.Reference, c.Revision, id, c.amountMinor, reservationRequested, reservationReduced)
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
		WHERE r.claim_reference=$1 AND i.message=$3 AND NOT EXISTS (
			SELECT FROM payments.refund_verification WHERE refusal_event_id=$2)
		ORDER BY r.claim_revision DESC LIMIT 1`, answer.Reference, answer.EventID, reservationRequested).Scan(&reference)
	if errors.Is(err, pgx.ErrNoRows) {
		return answer.Reference, nil
	}
	return reference, err
}

func updateRefundClaim(ctx context.Context, tx pgx.Tx, c RefundClaim) error {
	tag, err := tx.Exec(ctx, `UPDATE payments.refund_claim SET state=$2,credit_reference=NULLIF($3,''),
		refusal_reason=NULLIF($4,''),journal_lock_request=NULLIF($5,''),approved_by_system=$6,
		cancellation_pending=$7,net_residual_minor=$9,voucher_number=NULLIF($10,''),amount_minor=$11,revision=revision+1
		WHERE reference=$1 AND revision=$8 AND amount_minor>=$11`, c.Reference, c.State, c.CreditReference,
		c.RefusalReason, c.JournalLockRequest, c.ApprovedBySystem, c.cancellationPending, c.Revision-1, c.residualMinor, c.VoucherNumber, c.amountMinor)
	if err == nil && tag.RowsAffected() != 1 {
		return domain.ErrConflict
	}
	return err
}
