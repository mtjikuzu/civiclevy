package payments

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const initiationPrefix = "PBI-"

func saveInitiation(ctx context.Context, tx pgx.Tx, row storedPaymentOrder, transfer BankTransfer) error {
	_, err := tx.Exec(ctx, `INSERT INTO payments.payment_initiation
		(end_to_end_id, order_reference, bank_account, channel, amount_minor, created_at)
		VALUES ($1,$2,$3,$4,$5,$6)`, transfer.EndToEndID, row.Reference,
		transfer.BankAccount, transfer.Channel, row.AmountMinor, row.UpdatedAt)
	if err != nil {
		return err
	}
	return tx.QueryRow(ctx, `UPDATE payments.payment_order
		SET end_to_end_id=$1, updated_at=$2, revision=revision+1
		WHERE reference=$3 AND revision=$4 RETURNING revision`,
		row.EndToEndID, row.UpdatedAt, row.Reference, row.Revision-1).Scan(&row.Revision)
}

type initiatedTransfer struct {
	order, account, channel string
	amount                  int64
}

func lookupInitiation(ctx context.Context, tx pgx.Tx, id string) (initiatedTransfer, error) {
	if !strings.HasPrefix(id, initiationPrefix) {
		return initiatedTransfer{}, nil
	}
	var transfer initiatedTransfer
	err := tx.QueryRow(ctx, `SELECT order_reference, bank_account, channel, amount_minor
		FROM payments.payment_initiation WHERE end_to_end_id=$1`, id).
		Scan(&transfer.order, &transfer.account, &transfer.channel, &transfer.amount)
	if errors.Is(err, pgx.ErrNoRows) {
		return initiatedTransfer{}, nil
	}
	return transfer, err
}

func initiationConflict() error {
	return domain.NewConflict(domain.ReasonPaymentReferenceConflict, callbackReferencePointer, paymentConflictDetail)
}

// Extra arrival identities point at the same payment. Only its first part
// supplies the original booking details for clearance.
func addBankIdentity(ctx context.Context, tx pgx.Tx, reference string, identity paymentIdentity, at time.Time) error {
	_, err := tx.Exec(ctx, `INSERT INTO payments.payment_part
		(payment_reference, part_number, identity_kind, bank_account, entry_reference, created_at)
		SELECT $1, max(part_number)+1, $2, $3, $4, $5 FROM payments.payment_part
		WHERE payment_reference=$1`, reference, identity.Kind, identity.BankAccount, identity.EntryReference, at)
	return err
}
