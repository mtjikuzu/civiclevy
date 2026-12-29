package payments

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func insertRefundClaim(ctx context.Context, tx pgx.Tx, c *RefundClaim, minor int64, scale int, edition string, actor domain.PrincipalID) error {
	err := tx.QueryRow(ctx, `INSERT INTO payments.refund_claim
		(reference,taxpayer,account_reference,tax_type,payout_account_reference,amount_minor,currency,
		 fractional_digits,intake,state,credit_reference,requested_by,created_at,pack_version,refund_reference)
		SELECT ref,$1,$2,$3,$4,$5,$6,$7,'claim',$8,NULLIF($9,''),$10,$11,$12,ref
		FROM (SELECT 'RFC-' || nextval('payments.refund_claim_reference_seq') AS ref) AS claim
		ON CONFLICT (taxpayer) WHERE state IN ('submitted','verifying','reserved') DO NOTHING RETURNING reference`,
		c.TaxpayerReference, c.AccountReference, c.TaxType, c.PayoutAccountReference, minor, c.Currency,
		scale, c.State, c.CreditReference, actor, c.CreatedAt, edition).Scan(&c.Reference)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.NewConflict(domain.ReasonClaimAlreadyOpen, "/account", "The taxpayer already has an open refund claim.")
	}
	return err
}

func loadRefundClaim(ctx context.Context, tx pgx.Tx, ref string) (RefundClaim, error) {
	var c RefundClaim
	var minor int64
	var scale int
	err := tx.QueryRow(ctx, `SELECT reference,taxpayer,account_reference,tax_type,payout_account_reference,amount_minor,
		currency,fractional_digits,state,COALESCE(credit_reference,''),created_at,revision,
		COALESCE(refusal_reason,''),COALESCE(journal_lock_request,'')
		FROM payments.refund_claim WHERE reference=$1`, ref).Scan(&c.Reference, &c.TaxpayerReference,
		&c.AccountReference, &c.TaxType, &c.PayoutAccountReference, &minor, &c.Currency, &scale, &c.State,
		&c.CreditReference, &c.CreatedAt, &c.Revision, &c.RefusalReason, &c.JournalLockRequest)
	if errors.Is(err, pgx.ErrNoRows) {
		return RefundClaim{}, domain.ErrNotFound
	}
	if err != nil {
		return RefundClaim{}, err
	}
	amount, err := domain.NewMoney(c.Currency, scale, minor)
	c.Amount = amount.String()
	c.CreatedAt = c.CreatedAt.UTC()
	return c, err
}
