package accounting

import (
	"context"
	"strings"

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
	ID                int64
	EntryReference    string
	ValueOn           string
	AmountMinor       int64
	ReferenceText     string
	CreditorReference string
	Returned          bool
	Batch             bool
}

// BookedLines reads a bounded page of final statement entries in line id order.
func (q BankStatementLinesQuery) BookedLines(ctx context.Context, account string, after int64) ([]BookedLine, error) {
	account = strings.TrimSpace(account)
	if err := q.validate(account, after); err != nil {
		return nil, err
	}
	var page []BookedLine
	err := q.Store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT l.id, l.entry_reference, l.value_on::text, l.amount_minor,
			l.reference_text, l.creditor_reference,
			length(l.return_reason_code || l.original_entry_reference || l.original_end_to_end_reference) > 0,
			EXISTS (SELECT FROM bank_statement_line child WHERE child.parent_line_id = l.id)
			FROM bank_statement_line l JOIN bank_statement s ON s.id = l.statement_id
			WHERE s.kind = 'statement' AND l.bank_account = $1 AND l.id > $2
			ORDER BY l.id LIMIT 100`, account, after)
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
