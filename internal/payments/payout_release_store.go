package payments

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func updatePayoutBatchReleased(ctx context.Context, db store.DBTX,
	row storedPayoutBatch, previousRevision int,
) error {
	tag, err := db.Exec(ctx, `UPDATE `+payoutBatchTable+`
		SET state=$2, released_by=$3, released_at=$4, signature=$5,
		    signing_key_id=$6, revision=revision+1
		WHERE reference=$1 AND revision=$7`,
		row.Reference, row.State, row.ReleasedBy, row.ReleasedAt,
		row.Signature, row.SigningKeyID, previousRevision)
	if err == nil && tag.RowsAffected() != 1 {
		return domain.ErrConflict
	}
	return err
}

func updatePayoutBatchCancelled(ctx context.Context, db store.DBTX,
	row storedPayoutBatch, previousRevision int,
) error {
	tag, err := db.Exec(ctx, `UPDATE `+payoutBatchTable+`
		SET state=$2, cancelled_by=$3, cancelled_at=$4, revision=revision+1
		WHERE reference=$1 AND revision=$5`,
		row.Reference, row.State, row.CancelledBy, row.CancelledAt, previousRevision)
	if err == nil && tag.RowsAffected() != 1 {
		return domain.ErrConflict
	}
	return err
}

func markPayoutInstructionsSent(ctx context.Context, db store.DBTX,
	batchReference string,
) (int64, error) {
	tag, err := db.Exec(ctx, `UPDATE `+payoutInstructionTable+`
		SET state=$2 WHERE batch_reference=$1 AND state=$3`,
		batchReference, PayoutInstructionStateSent, PayoutInstructionStateQueued)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

func insertPayoutHandoff(ctx context.Context, db store.DBTX, row storedPayoutHandoff) error {
	_, err := db.Exec(ctx, `INSERT INTO `+payoutHandoffTable+`
		(batch_reference,message_id,state,attempts,created_at)
		VALUES ($1,$2,$3,$4,$5)`,
		row.BatchReference, row.MessageID, row.State, row.Attempts, row.CreatedAt)
	return err
}

func loadPayoutHandoff(ctx context.Context, db store.DBTX,
	batchReference string,
) (storedPayoutHandoff, error) {
	row, err := scanPayoutHandoff(db.QueryRow(ctx, `SELECT `+payoutHandoffColumns+`
		FROM `+payoutHandoffTable+` WHERE batch_reference=$1`, batchReference))
	if errors.Is(err, pgx.ErrNoRows) {
		return storedPayoutHandoff{}, domain.ErrNotFound
	}
	return row, err
}

func scanPayoutHandoff(row pgx.Row) (storedPayoutHandoff, error) {
	var out storedPayoutHandoff
	err := row.Scan(&out.BatchReference, &out.MessageID, &out.State, &out.Attempts,
		&out.LastError, &out.LastAttemptAt, &out.ConfirmedAt, &out.CreatedAt)
	out.CreatedAt = out.CreatedAt.UTC()
	utcTime(&out.LastAttemptAt)
	utcTime(&out.ConfirmedAt)
	return out, err
}

// An earlier bank import could confirm receipt without paying the operator.
// A confirmed handoff alone is insufficient evidence, since rejection also
// stops retries. Recheck the outcome under the batch lock before paying.
func listPendingPayoutHandoffs(ctx context.Context, db store.DBTX) ([]string, error) {
	rows, err := db.Query(ctx, `SELECT batch_reference FROM `+payoutHandoffTable+` h
		WHERE h.state=$1 OR (h.state=$2 AND EXISTS (
			SELECT 1 FROM `+operatorReimbursementTable+` r
			JOIN `+payoutInstructionTable+` i ON i.operator_reimbursement_reference=r.reference
			JOIN `+payoutBatchTable+` b ON b.reference=i.batch_reference
			WHERE i.batch_reference=h.batch_reference AND r.state=$3
			  AND (i.state=$4 OR (i.state=$5 AND b.state=$6))))
		ORDER BY batch_reference`,
		payoutHandoffStatePending, payoutHandoffStateConfirmed, OperatorReimbursementStatePending,
		PayoutInstructionStateSettled, PayoutInstructionStateSent, PayoutBatchStateAccepted)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func recordPayoutHandoffFailure(ctx context.Context, db store.DBTX,
	batchReference, message string, at time.Time,
) error {
	_, err := db.Exec(ctx, `UPDATE `+payoutHandoffTable+`
		SET attempts=attempts+1, last_error=$2, last_attempt_at=$3
		WHERE batch_reference=$1 AND state=$4`,
		batchReference, message, at, payoutHandoffStatePending)
	return err
}

func confirmPayoutHandoff(ctx context.Context, db store.DBTX,
	batchReference string, at time.Time,
) error {
	tag, err := db.Exec(ctx, `UPDATE `+payoutHandoffTable+`
		SET state=$2, attempts=attempts+1, last_error='', last_attempt_at=$3, confirmed_at=$3
		WHERE batch_reference=$1 AND state=$4`,
		batchReference, payoutHandoffStateConfirmed, at, payoutHandoffStatePending)
	if err == nil && tag.RowsAffected() != 1 {
		return domain.ErrNotFound
	}
	return err
}

// Bank evidence confirms receipt of the message without inventing another
// channel attempt or erasing the last transport error.
func reconcilePayoutHandoff(ctx context.Context, tx pgx.Tx, reference string, at time.Time) error {
	tag, err := tx.Exec(ctx, `UPDATE `+payoutHandoffTable+`
		SET state=$2, confirmed_at=$3 WHERE batch_reference=$1 AND state=$4`,
		reference, payoutHandoffStateConfirmed, at, payoutHandoffStatePending)
	if err == nil && tag.RowsAffected() != 1 {
		return domain.ErrConflict
	}
	return err
}
