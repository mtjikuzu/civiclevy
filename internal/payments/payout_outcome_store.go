package payments

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func findPayoutInstructionByReference(ctx context.Context, tx pgx.Tx,
	reference string,
) (storedPayoutInstruction, error) {
	// The legacy claim alias identifies only the first attempt. A late
	// return must never be applied to a subsequent payment.
	row, err := scanPayoutInstruction(tx.QueryRow(ctx, `SELECT `+payoutInstructionColumns+`
		FROM payments.payout_instruction i
		WHERE (i.end_to_end_id=$1 OR i.claim_reference=$1 OR
		       (i.tourist_claim_reference=$1 AND i.end_to_end_id=$3))
		  AND i.state <> $2
		ORDER BY (i.end_to_end_id=$1) DESC, i.created_at DESC, i.line_number DESC
		LIMIT 1`, reference, PayoutInstructionStateWithdrawn, touristPayoutEndToEndID(reference)))
	return row, payoutOutcomeScanError(err)
}

func lockSettledRefundInstruction(ctx context.Context, tx pgx.Tx,
	reference string,
) (storedPayoutInstruction, bool, error) {
	row, err := scanPayoutInstruction(tx.QueryRow(ctx, `SELECT `+payoutInstructionColumns+`
		FROM payments.payout_instruction i
		WHERE (i.end_to_end_id=$1 OR i.claim_reference=$1)
		  AND i.claim_reference IS NOT NULL
		  AND i.state=$2
		ORDER BY (i.end_to_end_id=$1) DESC, i.created_at DESC, i.line_number DESC
		LIMIT 1 FOR UPDATE OF i`, reference, PayoutInstructionStateSettled))
	if errors.Is(err, pgx.ErrNoRows) {
		return storedPayoutInstruction{}, false, nil
	}
	if err != nil {
		return storedPayoutInstruction{}, false, err
	}
	return row, true, nil
}

func firstSettledRefundInstruction(ctx context.Context, tx pgx.Tx,
	references []string,
) (storedPayoutInstruction, bool, error) {
	for _, reference := range references {
		if reference == "" {
			continue
		}
		row, found, err := lockSettledRefundInstruction(ctx, tx, reference)
		if err != nil || found {
			return row, found, err
		}
	}
	return storedPayoutInstruction{}, false, nil
}

func scanPayoutInstruction(row pgx.Row) (storedPayoutInstruction, error) {
	var item storedPayoutInstruction
	err := row.Scan(&item.BatchReference, &item.LineNumber, &item.ClaimReference,
		&item.TouristClaimReference, &item.OperatorReimbursementReference, &item.VerificationDepositReference, &item.PayoutAccountReference, &item.EndToEndID,
		&item.AmountMinor, &item.State, &item.CreatedAt)
	item.CreatedAt = item.CreatedAt.UTC()
	return item, err
}

func payoutOutcomeScanError(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrNotFound
	}
	return err
}

func updatePayoutInstructionOutcome(ctx context.Context, tx pgx.Tx,
	batchReference string, lineNumber int, from, to string,
) error {
	tag, err := tx.Exec(ctx, `UPDATE payments.payout_instruction
		SET state=$3
		WHERE batch_reference=$1 AND line_number=$2 AND state=$4`,
		batchReference, lineNumber, to, from)
	if err == nil && tag.RowsAffected() != 1 {
		return domain.ErrConflict
	}
	return err
}

func latestPayoutOutcomeReason(ctx context.Context, tx pgx.Tx,
	claimReference string,
) (string, error) {
	var reason string
	err := tx.QueryRow(ctx, `SELECT h.reason
		FROM core.history_record h
		JOIN payments.payout_instruction i
		  ON h.target = i.batch_reference || ':' || i.claim_reference
		WHERE h.target_kind='payout_instruction' AND i.claim_reference=$1
		  AND length(btrim(h.reason)) > 0
		ORDER BY h.id DESC LIMIT 1`, claimReference).Scan(&reason)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return reason, err
}
