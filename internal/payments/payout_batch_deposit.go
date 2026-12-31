package payments

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func (s *PayoutBatchService) loadVerificationDepositClaims(ctx context.Context,
	tx pgx.Tx, now time.Time,
) ([]batchClaim, error) {
	day := countrypack.StatutoryDay(s.pack, now)
	rows, err := tx.Query(ctx, `SELECT d.reference, d.account, d.amount_minor, d.remittance_text
		FROM payments.payout_verification_deposit d
		JOIN payments.payout_account_check c ON c.reference = d.reference
		WHERE c.method = $1 AND c.state = $2 AND c.expires_on >= $3::date
		  AND NOT EXISTS (
		    SELECT 1 FROM payments.payout_instruction i
		    WHERE i.verification_deposit_reference = d.reference
		      AND i.state <> $4
		  )
		ORDER BY d.created_at, d.reference`, payoutVerificationMethodMicroDeposit, payoutCheckStatePending,
		day, PayoutInstructionStateWithdrawn)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var claims []batchClaim
	for rows.Next() {
		var reference, account, remittance string
		var amount int64
		if err := rows.Scan(&reference, &account, &amount, &remittance); err != nil {
			return nil, err
		}
		claims = append(claims, batchClaim{
			kind: batchClaimDeposit, reference: reference, payoutAccountRef: account,
			amountMinor: amount, remittanceText: remittance,
		})
	}
	return claims, rows.Err()
}
