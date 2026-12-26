package acctest

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Load folds the journal in posting order from a single snapshot. Until the
// liability and credit tables supply references, their decimal IDs are keys.
func Load(ctx context.Context, db store.DBTX) (Ledger, error) {
	rows, err := db.Query(ctx, `
		SELECT j.journal_reference, e.business_reference, l.line_no,
		       l.ledger_account, l.side, l.amount_minor, coalesce(a.account_reference, ''),
		       coalesce(l.liability_id::text, ''), l.component, coalesce(l.credit_id::text, ''), l.bank_account
		FROM accounting.ledger_journal j
		JOIN accounting.ledger_entry e ON e.journal_id = j.id
		JOIN accounting.ledger_line l ON l.entry_id = e.id
		LEFT JOIN accounting.taxpayer_account a ON a.id = l.account_id
		ORDER BY j.id, e.id, l.line_no`)
	if err != nil {
		return Ledger{}, err
	}
	lines, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Line])
	if err != nil {
		return Ledger{}, err
	}
	return Fold(lines), nil
}
