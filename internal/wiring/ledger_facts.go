package wiring

import (
	"context"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// LedgerFacts adapts Accounting's published queries for other modules.
type LedgerFacts struct {
	lines accounting.BankStatementLinesQuery
}

// NewLedgerFacts builds the ledger facts adapter from the Accounting store.
func NewLedgerFacts(st *store.Store, pack *countrypack.Pack) *LedgerFacts {
	return &LedgerFacts{lines: accounting.BankStatementLinesQuery{Store: st, Pack: pack}}
}

// BankStatementLines returns one bank account's lines after the given line id.
func (f *LedgerFacts) BankStatementLines(ctx context.Context,
	bankAccount string, afterLineID int64,
) ([]accounting.BankStatementLine, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return f.lines.BankStatementLines(ctx, bankAccount, afterLineID)
}
