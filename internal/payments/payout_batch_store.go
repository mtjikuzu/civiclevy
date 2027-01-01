package payments

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	payoutForUpdate        = " FOR UPDATE"
	payoutBatchTable       = "payments.payout_batch"
	payoutInstructionTable = "payments.payout_instruction"
	payoutBatchColumns     = `reference,state,currency,fractional_digits,total_minor,
	prepared_by,prepared_at,released_by,released_at,signature,signing_key_id,
	cancelled_by,cancelled_at,withdrawn_by,withdrawn_at,revision,
	file_bytes,COALESCE(file_sha256,''),COALESCE(instruction_count,0),COALESCE(control_sum_minor,0)`
	payoutInstructionColumns = `batch_reference,line_number,COALESCE(claim_reference,''),
	COALESCE(tourist_claim_reference,''),COALESCE(operator_reimbursement_reference,''),
	COALESCE(verification_deposit_reference,''),
	payout_account_reference,end_to_end_id,amount_minor,state,created_at`
)

func livePayoutBatchClaims(ctx context.Context, db store.DBTX, refs []string) (map[string]bool, error) {
	return livePayoutBatchClaimColumn(ctx, db, "claim_reference", refs)
}

func liveTouristPayoutBatchClaims(ctx context.Context, db store.DBTX, refs []string) (map[string]bool, error) {
	return livePayoutBatchClaimColumn(ctx, db, "tourist_claim_reference", refs)
}

func livePayoutBatchClaimColumn(ctx context.Context, db store.DBTX,
	column string, refs []string,
) (map[string]bool, error) {
	rows, err := db.Query(ctx, `SELECT `+column+` FROM `+payoutInstructionTable+`
		WHERE `+column+` = ANY($1::text[]) AND state <> 'withdrawn'
		  AND (tourist_claim_reference IS NULL OR state IN ('queued','sent','settled'))`, refs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]bool, len(refs))
	for rows.Next() {
		var claim string
		if err := rows.Scan(&claim); err != nil {
			return nil, err
		}
		out[claim] = true
	}
	return out, rows.Err()
}

func nextPayoutBatchReference(ctx context.Context, db store.DBTX) (string, error) {
	var reference string
	err := db.QueryRow(ctx, `SELECT 'PBT-' || nextval('payments.payout_batch_reference_seq')`).
		Scan(&reference)
	return reference, err
}

func insertPayoutBatch(ctx context.Context, db store.DBTX, row storedPayoutBatch) error {
	_, err := db.Exec(ctx, `INSERT INTO `+payoutBatchTable+`
		(reference,state,currency,fractional_digits,total_minor,prepared_by,prepared_at,revision,
		 file_bytes,file_sha256,instruction_count,control_sum_minor)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`,
		row.Reference, row.State, row.Currency, row.FractionalDigits, row.TotalMinor,
		row.PreparedBy, row.PreparedAt, row.Revision,
		row.FileBytes, row.FileSHA256, row.InstructionCount, row.ControlSumMinor)
	return err
}

func insertPayoutInstruction(ctx context.Context, db store.DBTX, row storedPayoutInstruction) error {
	var refund, tourist, reimbursement, deposit any
	if row.ClaimReference != "" {
		refund = row.ClaimReference
	}
	if row.TouristClaimReference != "" {
		tourist = row.TouristClaimReference
	}
	if row.OperatorReimbursementReference != "" {
		reimbursement = row.OperatorReimbursementReference
	}
	if row.VerificationDepositReference != "" {
		deposit = row.VerificationDepositReference
	}
	_, err := db.Exec(ctx, `INSERT INTO `+payoutInstructionTable+`
		(batch_reference,line_number,claim_reference,tourist_claim_reference,
		 operator_reimbursement_reference,verification_deposit_reference,
		 payout_account_reference,end_to_end_id,amount_minor,state,created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
		row.BatchReference, row.LineNumber, refund, tourist, reimbursement, deposit,
		row.PayoutAccountReference, row.EndToEndID, row.AmountMinor, row.State, row.CreatedAt)
	return err
}

func loadPayoutBatch(ctx context.Context, db store.DBTX, reference string,
	lock bool,
) (storedPayoutBatch, error) {
	query := `SELECT ` + payoutBatchColumns + ` FROM ` + payoutBatchTable + ` WHERE reference=$1`
	if lock {
		query += payoutForUpdate
	}
	row, err := scanPayoutBatch(db.QueryRow(ctx, query, reference))
	if errors.Is(err, pgx.ErrNoRows) {
		return storedPayoutBatch{}, domain.ErrNotFound
	}
	return row, err
}

func listPayoutBatches(ctx context.Context, db store.DBTX) ([]storedPayoutBatch, error) {
	rows, err := db.Query(ctx, `SELECT `+payoutBatchColumns+` FROM `+payoutBatchTable+`
		ORDER BY prepared_at DESC, reference DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]storedPayoutBatch, 0)
	for rows.Next() {
		row, err := scanPayoutBatch(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func scanPayoutBatch(row rowScanner) (storedPayoutBatch, error) {
	var out storedPayoutBatch
	err := row.Scan(&out.Reference, &out.State, &out.Currency, &out.FractionalDigits,
		&out.TotalMinor, &out.PreparedBy, &out.PreparedAt,
		&out.ReleasedBy, &out.ReleasedAt, &out.Signature, &out.SigningKeyID,
		&out.CancelledBy, &out.CancelledAt, &out.WithdrawnBy, &out.WithdrawnAt, &out.Revision,
		&out.FileBytes, &out.FileSHA256, &out.InstructionCount, &out.ControlSumMinor)
	out.PreparedAt = out.PreparedAt.UTC()
	utcTime(&out.ReleasedAt)
	utcTime(&out.CancelledAt)
	utcTime(&out.WithdrawnAt)
	return out, err
}

func utcTime(at **time.Time) {
	if *at != nil {
		value := (*at).UTC()
		*at = &value
	}
}

func listPayoutInstructions(ctx context.Context, db store.DBTX,
	batchReference string,
) ([]storedPayoutInstruction, error) {
	return readPayoutInstructions(ctx, db, batchReference, false)
}

func readPayoutInstructions(ctx context.Context, db store.DBTX, batchReference string, lock bool) ([]storedPayoutInstruction, error) {
	query := `SELECT ` + payoutInstructionColumns + `
		FROM ` + payoutInstructionTable + ` WHERE batch_reference=$1 ORDER BY line_number`
	if lock {
		query += payoutForUpdate
	}
	rows, err := db.Query(ctx, query, batchReference)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (storedPayoutInstruction, error) {
		return scanPayoutInstruction(row)
	})
}

func updatePayoutBatchWithdrawn(ctx context.Context, db store.DBTX,
	row storedPayoutBatch, previousRevision int,
) error {
	tag, err := db.Exec(ctx, `UPDATE `+payoutBatchTable+`
		SET state=$2, withdrawn_by=$3, withdrawn_at=$4, revision=revision+1
		WHERE reference=$1 AND revision=$5`,
		row.Reference, row.State, row.WithdrawnBy, row.WithdrawnAt, previousRevision)
	if err == nil && tag.RowsAffected() != 1 {
		return domain.ErrConflict
	}
	return err
}

func withdrawPayoutInstructions(ctx context.Context, db store.DBTX,
	batchReference string,
) (int64, error) {
	tag, err := db.Exec(ctx, `UPDATE `+payoutInstructionTable+`
		SET state=$2 WHERE batch_reference=$1 AND state=$3`,
		batchReference, PayoutInstructionStateWithdrawn, PayoutInstructionStateQueued)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
