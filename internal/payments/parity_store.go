package payments

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

func nextLocalDay(ctx context.Context, tx pgx.Tx, first time.Time, today string) (time.Time, error) {
	var day time.Time
	err := tx.QueryRow(ctx, `SELECT least($2::text::date,
		(SELECT min(value_on) FROM payments.payment
		 WHERE state IN ('cleared','reversed') AND value_on >= $1::date),
		(SELECT min(day) FROM payments.parity_check WHERE day >= $1::date))`, first, today).Scan(&day)
	return day, err
}

const parityPartSource = ` FROM payments.payment p
	JOIN payments.payment_part_outcome o ON o.payment_reference=p.reference
	WHERE p.state IN ('cleared','reversed') AND p.value_on=$1::text::date`

func loadParityParts(ctx context.Context, tx pgx.Tx, day string) (map[string]parityParts, error) {
	rows, err := tx.Query(ctx, `SELECT p.bank_account,count(*), count(o.reversal_journal),
		coalesce(sum(o.amount_minor) FILTER (WHERE o.reversal_journal IS NULL),0)::bigint`+
		parityPartSource+` GROUP BY p.bank_account`, day)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byBank := make(map[string]parityParts)
	for rows.Next() {
		var bank string
		var parts parityParts
		if err := rows.Scan(&bank, &parts.received, &parts.reversed, &parts.netMinor); err != nil {
			return nil, err
		}
		byBank[bank] = parts
	}
	return byBank, rows.Err()
}

func loadParityEvidence(ctx context.Context, tx pgx.Tx, q ReceiptQuery) (evidenceSet, error) {
	rows, err := tx.Query(ctx, `SELECT o.reference, o.reversal_journal IS NOT NULL`+parityPartSource+` AND p.bank_account=$2`, q.FromOn, q.BankAccount)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	refs := make(evidenceSet)
	for rows.Next() {
		var ref string
		var reversed bool
		if err := rows.Scan(&ref, &reversed); err != nil {
			return nil, err
		}
		refs[ReceiptEvidenceReference{Kind: ReceiptEvidenceKindReceipt, Reference: ref}] = struct{}{}
		if reversed {
			refs[ReceiptEvidenceReference{Kind: ReceiptEvidenceKindReversal, Reference: ref}] = struct{}{}
		}
	}
	return refs, rows.Err()
}

func readParityChecks(ctx context.Context, tx pgx.Tx, day string) ([]ParityCheck, error) {
	rows, err := tx.Query(ctx, `SELECT bank_account, currency, state, payments_total, ledger_total,
		difference::text, references_compared, payments_only, ledger_only, checked_at
		FROM payments.parity_check WHERE day=$1::text::date ORDER BY bank_account`, day)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (ParityCheck, error) {
		c := ParityCheck{Day: day}
		err := row.Scan(&c.BankAccount, &c.Currency, &c.State, &c.Payments, &c.Ledger, &c.Difference,
			&c.ReferencesCompared, &c.PaymentsOnly, &c.LedgerOnly, &c.CheckedAt)
		return c, err
	})
}

func saveParityCheck(ctx context.Context, tx pgx.Tx, c ParityCheck, runID int64) error {
	_, err := tx.Exec(ctx, `INSERT INTO payments.parity_check AS p
		(day,bank_account,currency,state,payments_total,ledger_total,difference,
		 references_compared,payments_only,ledger_only,checked_at,run_id)
		VALUES ($1::text::date,$2,$3,$4,$5,$6,$7::text::numeric,$8,$9,$10,$11,$12)
		ON CONFLICT (day,bank_account) DO UPDATE SET
			currency=excluded.currency, state=excluded.state, payments_total=excluded.payments_total,
			ledger_total=excluded.ledger_total, difference=excluded.difference,
			references_compared=excluded.references_compared, payments_only=excluded.payments_only,
			ledger_only=excluded.ledger_only, checked_at=excluded.checked_at, run_id=excluded.run_id,
			revision=p.revision+1`, c.Day, c.BankAccount, c.Currency, c.State, c.Payments, c.Ledger, c.Difference,
		c.ReferencesCompared, c.PaymentsOnly, c.LedgerOnly, c.CheckedAt, runID)
	return err
}
