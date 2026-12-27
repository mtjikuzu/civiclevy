package accounting

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type extensionTarget struct {
	id                         int64
	account, taxpayer, taxType string
	office                     auth.Office
	start, end                 time.Time
}

// Serialize with postings on this account. Read balances and grants in a
// fresh statement after any competing transaction has committed.
func lockExtensionTarget(ctx context.Context, tx pgx.Tx, ref string) (extensionTarget, error) {
	var t extensionTarget
	err := tx.QueryRow(ctx, `SELECT l.id,a.account_reference,a.taxpayer_reference,a.tax_type,v.office,l.period_start,l.period_end
        FROM liability l JOIN taxpayer_account a ON a.id=l.account_id
        JOIN registration_view v USING(registration_reference,taxpayer_reference,tax_type)
        WHERE l.liability_reference=$1 FOR NO KEY UPDATE OF a FOR SHARE OF v`, ref).
		Scan(&t.id, &t.account, &t.taxpayer, &t.taxType, &t.office, &t.start, &t.end)
	if errors.Is(err, pgx.ErrNoRows) {
		return t, domain.ErrNotFound
	}
	return t, err
}

type extensionState struct {
	due, statutory time.Time
	grants         int
	payable, open  bool
}

func (t extensionTarget) state(ctx context.Context, tx pgx.Tx, except int64) (extensionState, error) {
	var s extensionState
	err := tx.QueryRow(ctx, `SELECT greatest(d.due_on,(SELECT max(due_on) FROM payment_extension WHERE liability_id=l.id)),
        d.statutory_due_on,(SELECT count(*) FROM payment_extension WHERE liability_id=l.id),
        l.settlement IN ('open','part_settled') AND EXISTS (
            SELECT FROM liability_balance WHERE liability_id=l.id AND debit_minor>credit_minor),
        EXISTS (SELECT FROM request WHERE kind='payment_extension' AND payload->>'liability_reference'=l.liability_reference
            AND state IN ('draft','pending_approval','sent_back','approved') AND id<>$2)
        FROM liability l JOIN liability_due_date d ON d.liability_id=l.id
        WHERE l.id=$1 ORDER BY d.recorded_at DESC,d.id DESC LIMIT 1`, t.id, except).
		Scan(&s.due, &s.statutory, &s.grants, &s.payable, &s.open)
	return s, err
}

func grantExtension(ctx context.Context, tx pgx.Tx, id, request int64, p paymentExtension, statutory, at time.Time) error {
	_, err := tx.Exec(ctx, `WITH grant_date AS (
        INSERT INTO payment_extension (liability_id,sequence,due_on,request_id)
        VALUES ($1,$2,$3::text::date,$4) RETURNING liability_id,due_on
    )
    INSERT INTO liability_due_date (liability_id,due_on,statutory_due_on,cause,recorded_at)
    SELECT liability_id,due_on,$5,'payment_extension',$6 FROM grant_date`, id, p.Sequence, p.Due, request, statutory, at)
	if err != nil {
		return err
	}
	return queueDueDateRecalculation(ctx, tx, id, at)
}
