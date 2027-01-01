package payments

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	touristPayoutTable   = "payments.tourist_payout"
	touristPayoutColumns = `claim,mode,amount_minor,paying_account,
		COALESCE(payout_account_reference,''),evidence_sha256,state,recorded_by,
		recorded_at,confirmed_at,revision,attempt`

	touristPayoutStateQueued = "queued"
	touristPayoutStatePaid   = "paid"
)

type storedTouristPayout struct {
	Claim                  string
	Attempt                int
	Mode                   string
	AmountMinor            int64
	PayingAccount          string
	PayoutAccountReference string
	EvidenceSHA256         string
	State                  string
	RecordedBy             string
	RecordedAt             time.Time
	ConfirmedAt            *time.Time
	Revision               int
}

func scanTouristPayout(row pgx.Row) (storedTouristPayout, error) {
	var out storedTouristPayout
	err := row.Scan(&out.Claim, &out.Mode, &out.AmountMinor, &out.PayingAccount,
		&out.PayoutAccountReference, &out.EvidenceSHA256, &out.State,
		&out.RecordedBy, &out.RecordedAt, &out.ConfirmedAt, &out.Revision, &out.Attempt)
	if errors.Is(err, pgx.ErrNoRows) {
		return storedTouristPayout{}, domain.ErrNotFound
	}
	if err != nil {
		return storedTouristPayout{}, err
	}
	out.RecordedAt = out.RecordedAt.UTC()
	if out.ConfirmedAt != nil {
		at := out.ConfirmedAt.UTC()
		out.ConfirmedAt = &at
	}
	return out, nil
}

func insertTouristPayout(ctx context.Context, tx pgx.Tx, row storedTouristPayout) error {
	var account any
	if row.PayoutAccountReference != "" {
		account = row.PayoutAccountReference
	}
	_, err := tx.Exec(ctx, `INSERT INTO `+touristPayoutTable+`
		(claim,mode,amount_minor,paying_account,payout_account_reference,
		 evidence_sha256,state,recorded_by,recorded_at,revision,attempt)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
		row.Claim, row.Mode, row.AmountMinor, row.PayingAccount, account,
		row.EvidenceSHA256, row.State, row.RecordedBy, row.RecordedAt, row.Revision, max(1, row.Attempt))
	if isUniqueViolation(err, "tourist_payout_card_evidence_idx") {
		return domain.NewConflict(domain.ReasonEvidenceConflict, payoutVerificationEvidencePointer,
			"This card receipt has already been used for a payout.")
	}
	return err
}

func confirmTouristPayout(ctx context.Context, tx pgx.Tx, claim string, at time.Time) error {
	tag, err := tx.Exec(ctx, `UPDATE `+touristPayoutTable+`
		SET state=$2, confirmed_at=$3, revision=revision+1
		WHERE claim=$1 AND state=$4 AND returned_at IS NULL`, claim, touristPayoutStatePaid, at, touristPayoutStateQueued)
	if err == nil && tag.RowsAffected() != 1 {
		return domain.ErrConflict
	}
	return err
}

func lockTouristPayout(ctx context.Context, tx pgx.Tx, claim string) (storedTouristPayout, error) {
	return scanTouristPayout(tx.QueryRow(ctx, `SELECT `+touristPayoutColumns+`
		FROM `+touristPayoutTable+` WHERE claim=$1 AND returned_at IS NULL FOR UPDATE`, claim))
}

func readTouristClaimRefundAmount(ctx context.Context, tx pgx.Tx, claim string) (int64, error) {
	var amount int64
	err := tx.QueryRow(ctx, `SELECT COALESCE(sum(vat_minor), 0)
		FROM payments.tourist_invoice WHERE claim=$1`, claim).Scan(&amount)
	return amount, err
}

func touristPayoutReady(pack *countrypack.Pack, row storedTouristClaim,
	payout storedTouristPayout,
) bool {
	if pack == nil || row.Reference == "" || row.State != TouristClaimStatePayoutQueued ||
		row.Currency != pack.Currency || row.FractionalDigits != pack.FractionalDigits ||
		payout.Claim != row.Reference || payout.AmountMinor <= 0 ||
		(payout.Mode != countrypack.TouristRefundPayoutBankTransfer &&
			payout.Mode != countrypack.TouristRefundPayoutOperator) ||
		payout.PayoutAccountReference == "" || row.PayoutMode != payout.Mode {
		return false
	}
	return true
}

func lockTouristPayoutDestinationAccount(ctx context.Context, tx pgx.Tx,
	reference string,
) (storedPayoutAccount, error) {
	account, err := lockPayoutAccount(ctx, tx, reference)
	if err != nil {
		return storedPayoutAccount{}, err
	}
	if err := (RefundDestination{State: account.State}).RequireVerified(); err != nil {
		return storedPayoutAccount{}, err
	}
	return account, nil
}
