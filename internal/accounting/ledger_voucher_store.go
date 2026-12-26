package accounting

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// Hold the selected chart rows through submission or completion so a pack
// refresh cannot retire a leaf between validation and posting.
func voucherAccounts(ctx context.Context, tx pgx.Tx, lines []postingLine) (map[string]ledgerAccount, error) {
	codes := make([]string, len(lines))
	for i, l := range lines {
		codes[i] = l.code
	}
	rows, err := tx.Query(ctx, `SELECT code,active,leaf,taxpayer_level,manual_allowed FROM ledger_account
		WHERE code=ANY($1) ORDER BY code FOR SHARE`, codes)
	if err != nil {
		return nil, err
	}
	accounts := make(map[string]ledgerAccount)
	var a ledgerAccount
	_, err = pgx.ForEachRow(rows, []any{&a.Code, &a.Active, &a.Leaf, &a.TaxpayerLevel, &a.ManualAllowed}, func() error {
		accounts[a.Code] = a
		return nil
	})
	return accounts, err
}
