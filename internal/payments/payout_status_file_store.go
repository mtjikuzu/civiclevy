package payments

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	fieldCurrency             = "currency"
	payoutStatusFileTable     = "payments.payout_status_file"
	payoutStatusFileDigestKey = "payout_status_file_digest_key"
	payoutStatusFileColumns   = `reference,message_id,original_message_id,batch_reference,file_sha256,created_at,loaded_at,loaded_by,applied,revision`
)

func payoutStatusFileStored(ctx context.Context, db store.DBTX, digest string) (bool, error) {
	var exists bool
	err := db.QueryRow(ctx, `SELECT EXISTS (SELECT FROM `+payoutStatusFileTable+`
		WHERE file_sha256=$1)`, digest).Scan(&exists)
	return exists, err
}

func latestAppliedPayoutStatusTime(ctx context.Context, db store.DBTX,
	batchReference string,
) (time.Time, bool, error) {
	var latest *time.Time
	err := db.QueryRow(ctx, `SELECT max(created_at) FROM `+payoutStatusFileTable+`
		WHERE batch_reference=$1 AND applied`, batchReference).Scan(&latest)
	if err != nil || latest == nil {
		return time.Time{}, false, err
	}
	return latest.UTC(), true, nil
}

func insertPayoutStatusFile(ctx context.Context, tx pgx.Tx, content []byte,
	row storedPayoutStatusFile,
) (storedPayoutStatusFile, error) {
	row.Reference = ""
	row.Revision = 1
	err := tx.QueryRow(ctx, `INSERT INTO `+payoutStatusFileTable+`
		(message_id,original_message_id,batch_reference,file_sha256,created_at,
		 loaded_at,loaded_by,applied,group_status,file_bytes)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
		RETURNING `+payoutStatusFileColumns,
		row.MessageID, row.OriginalMessageID, row.BatchReference, row.FileSHA256,
		row.CreatedAt, row.LoadedAt, row.LoadedBy, row.Applied, row.GroupStatus, content).
		Scan(&row.Reference, &row.MessageID, &row.OriginalMessageID, &row.BatchReference,
			&row.FileSHA256, &row.CreatedAt, &row.LoadedAt, &row.LoadedBy, &row.Applied, &row.Revision)
	if isUniqueViolation(err, payoutStatusFileDigestKey) {
		return storedPayoutStatusFile{}, payoutStatusFileAlreadyLoaded()
	}
	return row, err
}

func payoutBatchesForEndToEnd(ctx context.Context, db store.DBTX,
	endToEndIDs []string,
) ([]string, error) {
	rows, err := db.Query(ctx, `SELECT DISTINCT batch_reference
		FROM `+payoutInstructionTable+`
		WHERE end_to_end_id = ANY($1::text[]) AND state <> $2
		ORDER BY batch_reference`, endToEndIDs, PayoutInstructionStateWithdrawn)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var refs []string
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			return nil, err
		}
		refs = append(refs, ref)
	}
	return refs, rows.Err()
}

func updatePayoutBatchStatus(ctx context.Context, db store.DBTX,
	row storedPayoutBatch, previousRevision int,
) error {
	tag, err := db.Exec(ctx, `UPDATE `+payoutBatchTable+`
		SET state=$2, revision=revision+1
		WHERE reference=$1 AND revision=$3`,
		row.Reference, row.State, previousRevision)
	if err == nil && tag.RowsAffected() != 1 {
		return domain.ErrConflict
	}
	return err
}

func settlePayoutInstructionRow(ctx context.Context, db store.DBTX,
	batchReference string, lineNumber int,
) error {
	tag, err := db.Exec(ctx, `UPDATE `+payoutInstructionTable+`
		SET state=$3
		WHERE batch_reference=$1 AND line_number=$2 AND state=$4`,
		batchReference, lineNumber, PayoutInstructionStateSettled, PayoutInstructionStateSent)
	if err == nil && tag.RowsAffected() != 1 {
		return domain.ErrConflict
	}
	return err
}

func insertPayoutStatusLines(ctx context.Context, tx pgx.Tx, reference string, lines []payoutStatusLine) error {
	if len(lines) == 0 {
		return nil
	}
	_, err := tx.CopyFrom(ctx, pgx.Identifier{"payments", "payout_status_file_line"},
		[]string{"file_reference", "line_number", "end_to_end_id", "status", fieldReason,
			"amount_text", "amount_minor", fieldCurrency, "hold_reason"},
		pgx.CopyFromSlice(len(lines), func(i int) ([]any, error) {
			line := lines[i]
			var amount, currency, hold *string
			if line.Amount != nil {
				amount, currency = &line.Amount.Value, &line.Amount.Currency
			}
			if line.hold != "" {
				hold = &line.hold
			}
			return []any{reference, i + 1, line.EndToEndID, line.Status, line.Reason, amount, line.minor, currency, hold}, nil
		}))
	return err
}

// Serialize with incoming evidence on the failed instructions, then take a
// fresh snapshot. The ledger account follows the credit across destinations.
func refundSettlementHeld(ctx context.Context, tx pgx.Tx, account string, claims []string) (bool, error) {
	const failed = ` FROM payments.payout_instruction i
		JOIN payments.refund_claim c ON c.reference=i.claim_reference
		WHERE i.state='failed' AND (c.account_reference=$1 OR c.account_reference IN (
			SELECT account_reference FROM payments.refund_claim WHERE reference=ANY($2::text[])
		))`
	if _, err := tx.Exec(ctx, `SELECT i.batch_reference`+failed+`
		ORDER BY i.batch_reference, i.line_number FOR SHARE OF i`, account, claims); err != nil {
		return false, err
	}
	var held bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1`+failed+` AND EXISTS (
		SELECT FROM payments.payout_status_file_line l
		JOIN payments.payout_status_file f ON f.reference=l.file_reference
		WHERE f.batch_reference=i.batch_reference AND l.end_to_end_id=i.end_to_end_id
			AND l.status='ACSC' AND l.hold_reason IS NOT NULL))`, account, claims).Scan(&held)
	return held, err
}

func refundSettlementConflict() error {
	return domain.NewConflict(domain.ReasonRefundHoldActive, "/account",
		"A bank settlement conflicts with a failed payout on this account. Reconcile the payout before claiming again.")
}

func guardRefundSettlements(ctx context.Context, tx pgx.Tx, references []string) error {
	if len(references) == 0 {
		return nil
	}
	held, err := refundSettlementHeld(ctx, tx, "", references)
	if err != nil {
		return err
	}
	if held {
		return refundSettlementConflict()
	}
	return nil
}
