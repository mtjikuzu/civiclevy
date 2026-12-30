package payments

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
)

// Lock the destination until the claim is saved. The open-claim index also
// protects against a concurrent manual request using a different destination.
func assessmentDestination(ctx context.Context, tx pgx.Tx, c *RefundClaim) (bool, error) {
	open, err := hasOpenRefundClaim(ctx, tx, c.TaxpayerReference)
	if err != nil || open {
		return open, err
	}
	err = tx.QueryRow(ctx, eligiblePayoutAccounts+`
		ORDER BY a.created_at DESC, a.reference LIMIT 1 FOR UPDATE OF a`,
		c.TaxpayerReference, PayoutAccountStateVerified, PayoutAccountStateCoolingOff).Scan(&c.PayoutAccountReference)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return false, err
}

func requestPayoutAccount(ctx context.Context, tx pgx.Tx, c RefundClaim) error {
	id := PayoutAccountRequiredAction + ":" + c.AccountReference
	var sent bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM payments.outbox WHERE event_id=$1)`, id).Scan(&sent)
	if err != nil || sent {
		return err
	}
	data, err := json.Marshal(PayoutAccountRequired{
		SchemaID: SchemaPayoutAccountRequired, SchemaVersion: 1,
		AccountReference: c.AccountReference, TaxpayerReference: c.TaxpayerReference,
	})
	if err != nil {
		return err
	}
	return appendPaymentEvent(ctx, tx, Event{
		ID: id, Type: PayoutAccountRequiredType, Subject: c.AccountReference, Time: c.CreatedAt, Data: data,
	}, 0)
}
