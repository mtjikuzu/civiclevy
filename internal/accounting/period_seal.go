package accounting

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func priorSeal(ctx context.Context, tx pgx.Tx, month string) ([]byte, error) {
	var previous []byte
	err := tx.QueryRow(ctx, `SELECT s.content_sha256 FROM accounting_period p
	LEFT JOIN period_seal s ON s.period=p.period AND p.state='closed'
	WHERE p.period<$1 ORDER BY p.period DESC LIMIT 1`, month).Scan(&previous)
	if errors.Is(err, pgx.ErrNoRows) {
		return make([]byte, sha256.Size), nil
	}
	if err == nil && previous == nil {
		return nil, domain.NewConflict(domain.ReasonPreviousPeriodOpen, periodPointer, "Seal the previous period first.")
	}
	return previous, err
}

// Version 1 fixes the order and types of the fields. Neither session time
// zone nor future columns may change the digest. LEFT JOIN retains nil entries.
const sealRows = `SELECT j.id,j.journal_reference,(extract(epoch FROM j.recorded_at)*1000000)::bigint,
	j.posting_period,j.actor,j.voucher_number,j.pack_version,j.reason_code,j.evidence_sha256,
	e.id,e.source,e.kind,e.business_reference,e.content_sha256,to_char(e.effective_on,'YYYY-MM-DD'),
	e.currency,e.nil,e.reverses_entry_id,e.reason,
	l.id,l.line_no,l.ledger_account,l.side,l.amount_minor,l.account_id,l.liability_id,l.credit_id,l.component,l.bank_account,l.tax_type
	FROM ledger_journal j LEFT JOIN ledger_entry e ON e.journal_id=j.id LEFT JOIN ledger_line l ON l.entry_id=e.id
	WHERE j.posting_period=$1 ORDER BY j.id,e.id,l.line_no`

// Prefix the month and newline-delimited JSON arrays with the raw prior
// digest. Stream one row at a time, including the empty month's prefix.
func sealPeriod(ctx context.Context, tx pgx.Tx, month string, previous []byte) ([]byte, error) {
	rows, err := tx.Query(ctx, sealRows, month)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	hash := sha256.New()
	hash.Write(previous)
	hash.Write([]byte(month + "\n"))
	encoder := json.NewEncoder(hash)
	const journalColumn, entryColumn = 0, 9
	var first, last, entry, count int64
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			return nil, err
		}
		last = values[journalColumn].(int64)
		if first == 0 {
			first = last
		}
		if id, ok := values[entryColumn].(int64); ok && entry != id {
			entry = id
			count++
		}
		if err := encoder.Encode(values); err != nil {
			return nil, err
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	digest := hash.Sum(nil)
	_, err = tx.Exec(ctx, `INSERT INTO period_seal(period,first_journal_id,last_journal_id,entry_count,content_sha256,previous_sha256)
	VALUES($1,nullif($2::bigint,0),nullif($3::bigint,0),$4,$5,$6)`, month, first, last, count, digest, previous)
	return digest, err
}
