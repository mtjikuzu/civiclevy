package payments

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type storedRefundClaim struct {
	RegistrationReference  string
	Reference              string
	Taxpayer               string
	AccountReference       string
	TaxType                string
	PayoutAccountReference string
	AmountMinor            int64
	ResidualMinor          *int64
	Currency               string
	FractionalDigits       int
	State                  string
	RefundReference        string
	CreatedAt              time.Time
	Revision               int
}

const refundClaimListColumns = `reference,taxpayer,account_reference,tax_type,payout_account_reference,
	amount_minor,currency,fractional_digits,state,coalesce(refund_reference,''),created_at,revision,net_residual_minor,coalesce(registration_reference,'')`

func listRefundClaimsByTaxpayer(ctx context.Context, db store.DBTX, taxpayer string) ([]storedRefundClaim, error) {
	rows, err := db.Query(ctx, `SELECT `+refundClaimListColumns+` FROM payments.refund_claim
		WHERE taxpayer=$1 ORDER BY created_at,reference`, taxpayer)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (storedRefundClaim, error) {
		var c storedRefundClaim
		err := row.Scan(&c.Reference, &c.Taxpayer, &c.AccountReference, &c.TaxType,
			&c.PayoutAccountReference, &c.AmountMinor, &c.Currency, &c.FractionalDigits, &c.State,
			&c.RefundReference, &c.CreatedAt, &c.Revision, &c.ResidualMinor, &c.RegistrationReference)
		c.CreatedAt = c.CreatedAt.UTC()
		return c, err
	})
}

const refundAlreadyOpenDetail = "The taxpayer already has an open refund claim."

func ensureRefundClaimAvailable(ctx context.Context, tx pgx.Tx, taxpayer string) error {
	open, err := hasOpenRefundClaim(ctx, tx, taxpayer)
	if err != nil {
		return err
	}
	if open {
		return domain.NewConflict(domain.ReasonClaimAlreadyOpen, "/account", refundAlreadyOpenDetail)
	}
	return nil
}

// Keep automatic intake and the conflict target aligned with the open-claim index.
const openRefundClaim = `(state IN ('submitted','verifying','reserved','pending_approval','reducing','approved','awaiting_funding','offsetting','queued') OR cancellation_pending)`

func hasOpenRefundClaim(ctx context.Context, tx pgx.Tx, taxpayer string) (bool, error) {
	var open bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM payments.refund_claim
		WHERE taxpayer=$1 AND `+openRefundClaim+`)`, taxpayer).Scan(&open)
	return open, err
}

func insertRefundClaim(ctx context.Context, tx pgx.Tx, c *RefundClaim, minor int64,
	pack *countrypack.Pack, actor domain.PrincipalID, intake string,
) (bool, error) {
	held, err := refundSettlementHeld(ctx, tx, c.AccountReference, nil)
	if held && intake == RefundIntakeClaim {
		return false, refundSettlementConflict()
	}
	// Automatic intake leaves disputed accounts for reconciliation and
	// continues scanning the remaining accounts.
	if err != nil || held {
		return false, err
	}
	c.amountMinor = minor
	const insert = `INSERT INTO payments.refund_claim
		(reference,taxpayer,account_reference,tax_type,payout_account_reference,amount_minor,currency,
		 fractional_digits,intake,state,credit_reference,requested_by,created_at,pack_version,refund_reference,
		 case_reference,registration_reference)
		SELECT ref,$1,$2,$3,$4,$5,$6,$7,$8,$9,NULLIF($10,''),$11,$12,$13,
		       COALESCE(NULLIF($14,''),ref),NULLIF($15,''),NULLIF($16,'')
		FROM (SELECT 'RFC-' || nextval('payments.refund_claim_reference_seq') AS ref) AS claim`
	query := insert + ` ON CONFLICT (taxpayer) WHERE ` + openRefundClaim + `
		DO NOTHING RETURNING reference`
	switch {
	case intake == RefundIntakeDeregistration:
		query = insert + ` ON CONFLICT (case_reference,tax_type) WHERE intake='deregistration'
			DO NOTHING RETURNING reference`
	case c.State == refundCarriedForward:
		query = insert + ` ON CONFLICT (account_reference,amount_minor) WHERE state='carried_forward'
			DO NOTHING RETURNING reference`
	}
	err = tx.QueryRow(ctx, query,
		c.TaxpayerReference, c.AccountReference, c.TaxType, c.PayoutAccountReference, minor, c.Currency,
		pack.FractionalDigits, intake, c.State, c.CreditReference, actor, c.CreatedAt, pack.Edition,
		c.RefundReference, c.CaseReference, c.RegistrationReference).Scan(&c.Reference)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

const refundClaimSelect = `SELECT reference,taxpayer,account_reference,tax_type,payout_account_reference,amount_minor,
	currency,fractional_digits,state,COALESCE(credit_reference,''),created_at,revision,
	COALESCE(refusal_reason,''),COALESCE(journal_lock_request,''),approved_by_system,cancellation_pending,
	net_residual_minor,COALESCE(voucher_number,''),
	COALESCE((SELECT v.reference FROM payments.refund_verification v
	WHERE v.claim_reference=c.reference AND v.state NOT IN ('released','declined')),''),
	COALESCE((SELECT e.reference FROM payments.enrichment_request e
	WHERE e.claim_reference=c.reference ORDER BY e.id DESC LIMIT 1),''),
	COALESCE((SELECT e.answer FROM payments.enrichment_request e
	WHERE e.claim_reference=c.reference ORDER BY e.id DESC LIMIT 1),''),
	intake,COALESCE(case_reference,''),COALESCE(registration_reference,''),COALESCE(refund_reference,'')
	FROM payments.refund_claim c WHERE c.reference=$1`

func scanRefundClaim(row pgx.Row) (RefundClaim, error) {
	var c RefundClaim
	err := row.Scan(&c.Reference, &c.TaxpayerReference,
		&c.AccountReference, &c.TaxType, &c.PayoutAccountReference, &c.amountMinor, &c.Currency, &c.fractionalDigits, &c.State,
		&c.CreditReference, &c.CreatedAt, &c.Revision, &c.RefusalReason, &c.JournalLockRequest,
		&c.ApprovedBySystem, &c.cancellationPending, &c.residualMinor, &c.VoucherNumber, &c.VerificationReference,
		&c.EnrichmentReference, &c.EnrichmentAnswer,
		&c.Intake, &c.CaseReference, &c.RegistrationReference, &c.RefundReference)
	if errors.Is(err, pgx.ErrNoRows) {
		return RefundClaim{}, domain.ErrNotFound
	}
	if err != nil {
		return RefundClaim{}, err
	}
	if c.VerificationReference != "" {
		c.PauseReason = filingHold
	}
	amount, err := domain.NewMoney(c.Currency, c.fractionalDigits, c.amountMinor)
	c.Amount = amount.String()
	if c.residualMinor != nil && err == nil {
		residual, err := domain.NewMoney(c.Currency, c.fractionalDigits, *c.residualMinor)
		if err != nil {
			return RefundClaim{}, err
		}
		c.NetResidual = residual.String()
	}
	c.CreatedAt = c.CreatedAt.UTC()
	return c, err
}

func loadRefundClaim(ctx context.Context, tx pgx.Tx, ref string) (RefundClaim, error) {
	return scanRefundClaim(tx.QueryRow(ctx, refundClaimSelect, ref))
}

func lockRefundClaim(ctx context.Context, tx pgx.Tx, ref string) (RefundClaim, error) {
	return scanRefundClaim(tx.QueryRow(ctx, refundClaimSelect+` FOR UPDATE`, ref))
}
