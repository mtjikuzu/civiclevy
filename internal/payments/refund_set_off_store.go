package payments

import (
	"context"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

// Keep the claim reference on the wire. Only a fresh approval after a
// refusal needs a different instruction key. A replay of any refusal maps
// back to the already refused first instruction.
func approvalInstructionKey(ctx context.Context, tx pgx.Tx, ref, eventID string) (string, error) {
	var revision int
	err := tx.QueryRow(ctx, `SELECT COALESCE(max(claim_revision),0)
		FROM payments.refund_approval_refusal WHERE claim_reference=$1 AND message=$3
		AND NOT EXISTS (SELECT FROM payments.refund_approval_refusal WHERE event_id=$2)`,
		ref, eventID, instructionRefundApproved).Scan(&revision)
	if revision > 0 {
		ref += ":" + strconv.Itoa(revision)
	}
	return ref, err
}

func recordApprovalRefusal(ctx context.Context, tx pgx.Tx, claim RefundClaim, answer InstructionAnswer) error {
	_, err := tx.Exec(ctx, `INSERT INTO payments.refund_approval_refusal
		(claim_reference,claim_revision,event_id,message) VALUES ($1,$2,$3,$4)`, claim.Reference, claim.Revision, answer.EventID, answer.Message)
	return err
}

func recordRefundSetOffs(ctx context.Context, tx pgx.Tx, claim RefundClaim, amounts []int64) error {
	if len(amounts) == 0 {
		return nil
	}
	_, err := tx.CopyFrom(ctx, pgx.Identifier{"payments", "refund_set_off"},
		[]string{"claim_reference", "line_number", "liability_reference", "amount_minor"},
		pgx.CopyFromSlice(len(amounts), func(i int) ([]any, error) {
			return []any{claim.Reference, i + 1, claim.SetOffs[i].LiabilityReference, amounts[i]}, nil
		}))
	return err
}

func loadRefundSetOffs(ctx context.Context, tx pgx.Tx, claim RefundClaim) ([]paymentcontract.LiabilityAmount, error) {
	rows, err := tx.Query(ctx, `SELECT liability_reference,amount_minor FROM payments.refund_set_off
		WHERE claim_reference=$1 ORDER BY line_number`, claim.Reference)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (paymentcontract.LiabilityAmount, error) {
		var item paymentcontract.LiabilityAmount
		var minor int64
		if err := row.Scan(&item.LiabilityReference, &minor); err != nil {
			return item, err
		}
		amount, err := domain.NewMoney(claim.Currency, claim.fractionalDigits, minor)
		item.Amount = amount.String()
		return item, err
	})
}
