package accounting

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// StatementWriteOff is written-off debt that is not extinguished and therefore
// stays visible on the statement under its own heading.
type StatementWriteOff struct {
	WriteOffReference  string `json:"write_off_reference"`
	LiabilityReference string `json:"liability_reference"`
	Tier               string `json:"tier"`
	Amount             string `json:"amount"`
	Extinguishes       bool   `json:"extinguishes"`
}

func (s accountReader) accountStatementWriteOffs(ctx context.Context, tx pgx.Tx, account, day string, cutoff time.Time) ([]StatementWriteOff, error) {
	rows, err := tx.Query(ctx, `SELECT w.write_off_reference, l.liability_reference, w.tier,
			w.amount_minor, w.extinguishes
		FROM write_off w JOIN liability l ON l.id=w.liability_id
		JOIN taxpayer_account a ON a.id=l.account_id
		JOIN ledger_entry we ON we.id=w.entry_id
		JOIN ledger_journal wj ON wj.id=we.journal_id
		LEFT JOIN ledger_entry re ON re.id=w.reinstated_by_entry_id
		LEFT JOIN ledger_journal rj ON rj.id=re.journal_id
		WHERE a.account_reference=$1 AND NOT w.extinguishes
			AND we.effective_on <= $2::date AND wj.recorded_at <= $3
			AND (w.reinstated_by_entry_id IS NULL OR re.effective_on > $2::date OR rj.recorded_at > $3)
		ORDER BY we.effective_on, w.id`, account, day, cutoff)
	if err != nil {
		return nil, err
	}
	return s.scanStatementWriteOffs(rows)
}

func (s accountReader) taxpayerStatementWriteOffs(ctx context.Context, tx pgx.Tx, taxpayer, currency, day string, cutoff time.Time) ([]StatementWriteOff, error) {
	rows, err := tx.Query(ctx, `SELECT w.write_off_reference, l.liability_reference, w.tier,
			w.amount_minor, w.extinguishes
		FROM write_off w JOIN liability l ON l.id=w.liability_id
		JOIN taxpayer_account a ON a.id=l.account_id
		JOIN ledger_entry we ON we.id=w.entry_id
		JOIN ledger_journal wj ON wj.id=we.journal_id
		LEFT JOIN ledger_entry re ON re.id=w.reinstated_by_entry_id
		LEFT JOIN ledger_journal rj ON rj.id=re.journal_id
		WHERE a.taxpayer_reference=$1 AND a.currency=$2 AND NOT w.extinguishes
			AND we.effective_on <= $3::date AND wj.recorded_at <= $4
			AND (w.reinstated_by_entry_id IS NULL OR re.effective_on > $3::date OR rj.recorded_at > $4)
		ORDER BY we.effective_on, w.id`, taxpayer, currency, day, cutoff)
	if err != nil {
		return nil, err
	}
	return s.scanStatementWriteOffs(rows)
}

func (s accountReader) scanStatementWriteOffs(rows pgx.Rows) ([]StatementWriteOff, error) {
	defer rows.Close()
	var out []StatementWriteOff
	var row StatementWriteOff
	var minor int64
	_, err := pgx.ForEachRow(rows, []any{&row.WriteOffReference, &row.LiabilityReference,
		&row.Tier, &minor, &row.Extinguishes}, func() error {
		out = append(out, row)
		return formatLedgerAmounts(s.pack, ledgerAmount{minor, &out[len(out)-1].Amount})
	})
	return out, err
}
