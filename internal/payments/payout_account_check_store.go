package payments

import (
	"context"
	"crypto/rand"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type pendingPayoutCheck struct {
	reference string
	maker     domain.PrincipalID
	digest    string
	revision  int
	method    string
	outcome   string
}

type providerCheckRow struct {
	Account     string
	Attempt     int
	Match       PayeeMatch
	State       string
	Maker       string
	Checker     string
	RecordedAt  time.Time
	ConfirmedAt *time.Time
}

func newPayoutAccountCheckReference() string {
	return "payoutcheck-" + strings.ToLower(rand.Text())
}

func lockPayoutAccount(ctx context.Context, tx pgx.Tx, reference string) (storedPayoutAccount, error) {
	row, err := scanPayoutAccount(tx.QueryRow(ctx,
		`SELECT `+payoutAccountColumns+` FROM payments.payout_account
		 WHERE reference = $1 FOR UPDATE`, reference))
	if errors.Is(err, pgx.ErrNoRows) {
		return storedPayoutAccount{}, domain.ErrNotFound
	}
	return row, err
}

func updatePayoutAccountState(ctx context.Context, tx pgx.Tx, before storedPayoutAccount,
	next payoutTransition, at time.Time,
) (storedPayoutAccount, error) {
	row, err := scanPayoutAccount(tx.QueryRow(ctx,
		`UPDATE payments.payout_account
		 SET state = $3, revision = revision + 1, updated_at = $4,
		     replaces = NULLIF($5::text, ''), cooling_until = NULLIF($6::text, '')::date
		 WHERE reference = $1 AND revision = $2
		 RETURNING `+payoutAccountColumns,
		before.Reference, before.Revision, next.state, at, next.replaces, next.until))
	if errors.Is(err, pgx.ErrNoRows) {
		return storedPayoutAccount{}, domain.NewConflict(domain.ReasonStaleRevision, "/revision",
			"The payout account changed before this verification committed.")
	}
	return row, err
}

// usedPayoutVerificationAttempts counts recorded checks plus wrong
// micro-deposit codes. Starting a micro-deposit challenge consumes no attempt
// until a wrong code is entered.
func usedPayoutVerificationAttempts(ctx context.Context, tx pgx.Tx, account string) (int, error) {
	var count int
	err := tx.QueryRow(ctx, `SELECT COALESCE(SUM(
		CASE WHEN method = $2 THEN code_attempts ELSE 1 END), 0)
		FROM payments.payout_account_check WHERE account = $1`,
		account, payoutVerificationMethodMicroDeposit).Scan(&count)
	return count, err
}

func nextPayoutCheckAttempt(ctx context.Context, tx pgx.Tx, account string) (int, error) {
	var attempt int
	err := tx.QueryRow(ctx, `SELECT COALESCE(MAX(attempt), 0) + 1
		FROM payments.payout_account_check WHERE account = $1`, account).Scan(&attempt)
	return attempt, err
}

func insertPayoutAccountCheck(ctx context.Context, tx pgx.Tx, account string, attempt int, cmd payoutVerification) error {
	_, err := tx.Exec(ctx, `INSERT INTO payments.payout_account_check
		(reference, account, attempt, method, evidence_sha256, state, maker, recorded_at)
		VALUES ($1, $2, $3, $4, $5, 'pending', $6, $7)`,
		newPayoutAccountCheckReference(), account, attempt, cmd.letter.Method,
		cmd.letter.EvidenceSHA256, cmd.actor.ID, cmd.at)
	return err
}

func insertProviderPayoutCheck(ctx context.Context, tx pgx.Tx, row providerCheckRow) error {
	_, err := tx.Exec(ctx, `INSERT INTO payments.payout_account_check
		(reference, account, attempt, method, outcome, state, maker, checker,
		 recorded_at, confirmed_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		newPayoutAccountCheckReference(), row.Account, row.Attempt,
		payoutVerificationMethodProvider, string(row.Match), row.State,
		row.Maker, row.Checker, row.RecordedAt, row.ConfirmedAt)
	return err
}

func lockPendingPayoutCheck(ctx context.Context, tx pgx.Tx, account string) (pendingPayoutCheck, error) {
	var check pendingPayoutCheck
	err := tx.QueryRow(ctx,
		`SELECT reference, maker, COALESCE(evidence_sha256, ''), revision, method,
		        COALESCE(outcome, '')
		 FROM payments.payout_account_check
		 WHERE account = $1 AND state = 'pending' FOR UPDATE`, account).
		Scan(&check.reference, &check.maker, &check.digest, &check.revision,
			&check.method, &check.outcome)
	if errors.Is(err, pgx.ErrNoRows) {
		return check, payoutAccountStateConflict()
	}
	return check, err
}

func decidePayoutCheck(ctx context.Context, tx pgx.Tx, check pendingPayoutCheck, cmd payoutVerification) error {
	tag, err := tx.Exec(ctx, `UPDATE payments.payout_account_check
		SET state = $3, checker = $4, revision = revision + 1, confirmed_at = $5
		WHERE reference = $1 AND revision = $2 AND state = 'pending'`,
		check.reference, check.revision, cmd.letter.Decision, cmd.actor.ID, cmd.at)
	if err == nil && tag.RowsAffected() == 0 {
		return domain.NewConflict(domain.ReasonStaleRevision, "/revision",
			"The payout account check changed before this confirmation committed.")
	}
	return err
}
