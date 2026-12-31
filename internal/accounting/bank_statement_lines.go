package accounting

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// BankStatementLinesQuery is Accounting's published query for the lines of one
// bank account after a line id. It returns every field of a loaded line and
// never writes.
type BankStatementLinesQuery struct {
	Store *Store
	Pack  *countrypack.Pack
}

// BankStatementLines returns the lines of one bank account whose id is after
// afterLineID in id order. A cursor of zero starts at the first line.
func (q BankStatementLinesQuery) BankStatementLines(ctx context.Context,
	bankAccount string, afterLineID int64,
) ([]BankStatementLine, error) {
	account := strings.TrimSpace(bankAccount)
	if err := q.validate(account, afterLineID); err != nil {
		return nil, err
	}
	var lines []BankStatementLine
	err := q.Store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, bankLineSelect+` WHERE l.bank_account=$1 AND l.id>$2 ORDER BY l.id`,
			account, afterLineID)
		if err != nil {
			return err
		}
		lines, err = collectBankLines(rows, q.Pack)
		return err
	})
	if err != nil {
		return nil, balanceFailure(err)
	}
	return lines, nil
}

func (q BankStatementLinesQuery) validate(account string, afterLineID int64) error {
	if q.Store == nil || q.Pack == nil || account == "" || afterLineID < 0 {
		return ErrBalanceUnavailable
	}
	if _, ok := bankLedgerAccount(q.Pack, account); !ok {
		return domain.ErrNotFound
	}
	return nil
}

// BookedLine is a signed statement entry. Batch marks a total whose children
// carry the individual transfers.
type BookedLine struct {
	ID                        int64
	Kind                      string
	EntryReference            string
	ValueOn                   string
	AmountMinor               int64
	ReferenceText             string
	CreditorReference         string
	ReturnReasonCode          string
	OriginalEntryReference    string
	OriginalEndToEndReference string
	Returned                  bool
	Batch                     bool
}

// BookedLines reads a bounded page of final statement entries in line id order.
func (q BankStatementLinesQuery) BookedLines(ctx context.Context, account string, after int64) ([]BookedLine, error) {
	return q.reportPage(ctx, account, after, true)
}

// ReportedLines includes notifications and intraday reports in the same
// cursor as statements. The load event retains the amount and value day
// when Accounting reused a line for the same sequence and entry.
func (q BankStatementLinesQuery) ReportedLines(ctx context.Context, account string, after int64) ([]BookedLine, error) {
	return q.reportPage(ctx, account, after, false)
}

// OldestLoadedLineAfter returns the load instant of the earliest reported line
// for one account whose report cursor is after afterLineID. It reports false
// when every reported line is at or before the cursor.
func (q BankStatementLinesQuery) OldestLoadedLineAfter(ctx context.Context,
	bankAccount string, afterLineID int64,
) (time.Time, bool, error) {
	account := strings.TrimSpace(bankAccount)
	if err := q.validate(account, afterLineID); err != nil {
		return time.Time{}, false, err
	}
	var oldest *time.Time
	err := q.Store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `WITH reports AS (
			SELECT l.id, e.event_time
			FROM bank_statement_line l
			JOIN bank_statement s ON s.id = l.statement_id
			JOIN outbox e ON e.event_id = 'bank-statement-loaded:' || s.statement_reference
			WHERE l.bank_account = $1 AND l.id > $2
			UNION ALL
			SELECT r.id, e.event_time
			FROM bank_statement s
			JOIN outbox e ON e.event_id = 'bank-statement-loaded:' || s.statement_reference
			CROSS JOIN LATERAL jsonb_to_recordset(
				CASE WHEN jsonb_typeof(e.data->'repeated_lines') = 'array'
					THEN e.data->'repeated_lines' ELSE '[]'::jsonb END
			) AS r(id bigint)
			WHERE s.bank_account = $1 AND r.id > $2
		)
		SELECT min(event_time) FROM reports`, account, afterLineID).Scan(&oldest)
	})
	if err != nil {
		return time.Time{}, false, balanceFailure(err)
	}
	if oldest == nil {
		return time.Time{}, false, nil
	}
	return oldest.UTC(), true, nil
}

func (q BankStatementLinesQuery) reportPage(ctx context.Context, account string, after int64, statementsOnly bool) ([]BookedLine, error) {
	account = strings.TrimSpace(account)
	if err := q.validate(account, after); err != nil {
		return nil, err
	}
	var page []BookedLine
	err := q.Store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `WITH reports AS (
			SELECT l.id, s.kind, l.id AS line_id, l.value_on::text, l.amount_minor
			FROM bank_statement_line l JOIN bank_statement s ON s.id = l.statement_id
			WHERE l.bank_account = $1 AND l.id > $2 AND (NOT $3 OR s.kind = 'statement')
			UNION ALL
			SELECT r.id, s.kind, r.line_id, r.value_on, r.amount_minor
			FROM bank_statement s JOIN outbox e ON e.event_id = 'bank-statement-loaded:' || s.statement_reference
			CROSS JOIN LATERAL jsonb_to_recordset(e.data->'repeated_lines')
				AS r(id bigint, line_id bigint, value_on text, amount_minor bigint)
			WHERE s.bank_account = $1 AND r.id > $2 AND (NOT $3 OR s.kind = 'statement')
			ORDER BY id LIMIT 100
		)
		SELECT r.id, r.kind, l.entry_reference, r.value_on, r.amount_minor,
			l.reference_text, l.creditor_reference, l.return_reason_code,
			l.original_entry_reference, l.original_end_to_end_reference,
			length(l.return_reason_code || l.original_entry_reference || l.original_end_to_end_reference) > 0,
			EXISTS (SELECT FROM bank_statement_line child WHERE child.parent_line_id = l.id)
		FROM reports r JOIN bank_statement_line l ON l.id = r.line_id
		ORDER BY r.id`, account, after, statementsOnly)
		if err != nil {
			return err
		}
		page, err = pgx.CollectRows(rows, pgx.RowToStructByPos[BookedLine])
		return err
	})
	if err != nil {
		return nil, balanceFailure(err)
	}
	return page, nil
}
