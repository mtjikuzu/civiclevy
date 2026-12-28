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
	if q.Store == nil || q.Pack == nil || account == "" || afterLineID < 0 {
		return nil, ErrBalanceUnavailable
	}
	if _, ok := bankLedgerAccount(q.Pack, account); !ok {
		return nil, domain.ErrNotFound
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
