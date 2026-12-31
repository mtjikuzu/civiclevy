package payments

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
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

func insertPayoutStatusFile(ctx context.Context, tx pgx.Tx,
	row storedPayoutStatusFile,
) (storedPayoutStatusFile, error) {
	row.Reference = ""
	row.Revision = 1
	err := tx.QueryRow(ctx, `INSERT INTO `+payoutStatusFileTable+`
		(message_id,original_message_id,batch_reference,file_sha256,created_at,
		 loaded_at,loaded_by,applied)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
		RETURNING `+payoutStatusFileColumns,
		row.MessageID, row.OriginalMessageID, row.BatchReference, row.FileSHA256,
		row.CreatedAt, row.LoadedAt, row.LoadedBy, row.Applied).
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
