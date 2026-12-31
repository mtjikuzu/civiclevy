package payments

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	payoutCheckStateRejected = "rejected"
	payoutCheckStateVerified = "verified"
)

type microDepositCheckRow struct {
	Reference   string
	Account     string
	Attempt     int
	CodeHash    string
	AmountMinor int64
	ExpiresOn   string
	RecordedAt  time.Time
}

type pendingMicroDepositCheck struct {
	Reference    string
	CodeHash     string
	AmountMinor  int64
	ExpiresOn    string
	CodeAttempts int
	Revision     int
}

type pendingVerificationDeposit struct {
	Reference      string
	Account        string
	AmountMinor    int64
	RemittanceText string
	CreatedAt      time.Time
}

func insertMicroDepositCheck(ctx context.Context, tx pgx.Tx, row microDepositCheckRow) error {
	_, err := tx.Exec(ctx, `INSERT INTO payments.payout_account_check
		(reference, account, attempt, method, state, maker, recorded_at,
		 code_hash, amount_minor, expires_on, code_attempts)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10::date, 0)`,
		row.Reference, row.Account, row.Attempt, payoutVerificationMethodMicroDeposit,
		payoutCheckStatePending, Source, row.RecordedAt,
		row.CodeHash, row.AmountMinor, row.ExpiresOn)
	return err
}

func insertPendingVerificationDeposit(ctx context.Context, tx pgx.Tx,
	row pendingVerificationDeposit,
) error {
	_, err := tx.Exec(ctx, `INSERT INTO payments.payout_verification_deposit
		(reference, account, amount_minor, remittance_text, created_at)
		VALUES ($1, $2, $3, $4, $5)`,
		row.Reference, row.Account, row.AmountMinor, row.RemittanceText, row.CreatedAt)
	return err
}

func lockPendingMicroDepositCheck(ctx context.Context, tx pgx.Tx,
	account string,
) (pendingMicroDepositCheck, bool, error) {
	var out pendingMicroDepositCheck
	err := tx.QueryRow(ctx, `SELECT reference, code_hash, amount_minor,
		to_char(expires_on, 'YYYY-MM-DD'), code_attempts, revision
		FROM payments.payout_account_check
		WHERE account = $1 AND method = $2 AND state = $3
		FOR UPDATE`, account, payoutVerificationMethodMicroDeposit, payoutCheckStatePending).
		Scan(&out.Reference, &out.CodeHash, &out.AmountMinor, &out.ExpiresOn,
			&out.CodeAttempts, &out.Revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return pendingMicroDepositCheck{}, false, nil
	}
	return out, err == nil, err
}

func incrementMicroDepositCodeAttempts(ctx context.Context, tx pgx.Tx,
	check pendingMicroDepositCheck,
) (pendingMicroDepositCheck, error) {
	var updated pendingMicroDepositCheck
	err := tx.QueryRow(ctx, `UPDATE payments.payout_account_check
		SET code_attempts = code_attempts + 1, revision = revision + 1
		WHERE reference = $1 AND revision = $2 AND state = $3
		RETURNING reference, code_hash, amount_minor,
			to_char(expires_on, 'YYYY-MM-DD'), code_attempts, revision`,
		check.Reference, check.Revision, payoutCheckStatePending).
		Scan(&updated.Reference, &updated.CodeHash, &updated.AmountMinor,
			&updated.ExpiresOn, &updated.CodeAttempts, &updated.Revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return pendingMicroDepositCheck{}, domain.ErrConflict
	}
	return updated, err
}

func closeMicroDepositCheck(ctx context.Context, tx pgx.Tx, check pendingMicroDepositCheck,
	cmd payoutVerification, state string,
) error {
	return decideMicroDepositCheck(ctx, tx, check, cmd, state)
}

func markMicroDepositCodeVerified(ctx context.Context, tx pgx.Tx, check pendingMicroDepositCheck,
	cmd payoutVerification,
) error {
	return decideMicroDepositCheck(ctx, tx, check, cmd, payoutCheckStateVerified)
}

func decideMicroDepositCheck(ctx context.Context, tx pgx.Tx, check pendingMicroDepositCheck,
	cmd payoutVerification, state string,
) error {
	tag, err := tx.Exec(ctx, `UPDATE payments.payout_account_check
		SET state = $3, checker = $4, confirmed_at = $5, revision = revision + 1
		WHERE reference = $1 AND revision = $2 AND state = $6`,
		check.Reference, check.Revision, state, cmd.actor.ID, cmd.at, payoutCheckStatePending)
	if err == nil && tag.RowsAffected() != 1 {
		return domain.NewConflict(domain.ReasonStaleRevision, "/revision",
			"The payout account check changed before this decision committed.")
	}
	return err
}
