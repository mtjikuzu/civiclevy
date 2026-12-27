package accounting

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// Lock the receipt across competing reports and its account across credit spends.
// Read the balance in a fresh statement after any competing writer has committed.
func lockAppliedReceipt(ctx context.Context, tx pgx.Tx, ref string) (appliedReceipt, error) {
	var r appliedReceipt
	err := tx.QueryRow(ctx, `SELECT r.entry_id,r.credit_id,c.account_id,r.amount_minor,
		r.payment_reference,r.bank_account,a.tax_type,r.value_on::text,r.revision
		FROM receipt r JOIN credit c ON c.id=r.credit_id JOIN taxpayer_account a ON a.id=c.account_id
		WHERE r.receipt_reference=$1 AND r.state='applied' FOR NO KEY UPDATE OF r,a`, ref).
		Scan(&r.entryID, &r.creditID, &r.accountID, &r.amount, &r.payment, &r.bank, &r.taxType, &r.valueOn, &r.revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, alreadyReversed()
	}
	if err != nil {
		return r, err
	}
	err = tx.QueryRow(ctx, `SELECT granted_minor-spent_minor FROM credit_balance WHERE credit_id=$1`, r.creditID).Scan(&r.unspent)
	return r, err
}

// The first entries in the journal correspond one-to-one with live allocations.
// Settle each affected liability once, before publishing its new open amounts.
func recordPaymentReleases(ctx context.Context, tx pgx.Tx, j postedJournal, ids []int64) error {
	_, err := tx.Exec(ctx, `INSERT INTO allocation
		(entry_id,credit_id,liability_id,component,amount_minor,policy,reverses_allocation_id)
		SELECT r.entry_id,a.credit_id,a.liability_id,a.component,a.amount_minor,a.policy,a.id
		FROM unnest($1::bigint[],$2::bigint[]) r(entry_id,original_id)
		JOIN allocation a ON a.id=r.original_id`, j.EntryIDs[:len(ids)], ids)
	if err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `WITH touched AS (
		SELECT DISTINCT l.id,l.revision FROM allocation a JOIN liability l ON l.id=a.liability_id
		WHERE a.id=ANY($1)
	), queued AS (
		INSERT INTO recalculation (liability_id,from_day,cause,queued_at)
		SELECT t.id,(SELECT due_on FROM liability_due_date WHERE liability_id=t.id
			ORDER BY recorded_at DESC,id DESC LIMIT 1),$2,$3 FROM touched t
	)
	UPDATE liability l SET revision=l.revision+1, settlement=CASE
		WHEN EXISTS (SELECT FROM allocation a WHERE a.liability_id=l.id AND a.reverses_allocation_id IS NULL
			AND NOT EXISTS (SELECT FROM allocation rev WHERE rev.reverses_allocation_id=a.id))
		THEN 'part_settled' ELSE 'open' END
	FROM touched t WHERE l.id=t.id AND l.revision=t.revision
	RETURNING l.liability_reference,old.settlement,l.settlement,l.revision`, ids, paymentReversalKind, j.RecordedAt)
	if err != nil {
		return err
	}
	changes, err := pgx.CollectRows(rows, scanSettlementChange)
	if err != nil {
		return err
	}
	return recordReleaseHistory(ctx, tx, j, changes)
}
