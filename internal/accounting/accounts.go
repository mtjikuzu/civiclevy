package accounting

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

// Account opening refusals.
var (
	ErrCurrencyNotLedgerCurrency = errors.New("currency_not_ledger_currency")
	ErrAccountTaxpayerMismatch   = errors.New("account belongs to a different taxpayer")
)

// AccountKey identifies one taxpayer account across activation and first use.
type AccountKey struct {
	Registration string
	TaxType      string
	Currency     string
}

// TaxpayerAccount identifies the stored account and its current revision.
type TaxpayerAccount struct {
	ID        int64
	Reference string
	Revision  int
}

// FindOrOpenAccount runs in the caller's transaction. Reusing an account
// neither rewrites the taxpayer nor advances the journal revision.
func FindOrOpenAccount(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack, key AccountKey, taxpayer string) (TaxpayerAccount, error) {
	if key.Currency != pack.Currency {
		return TaxpayerAccount{}, ErrCurrencyNotLedgerCurrency
	}
	var account TaxpayerAccount
	var owner string
	err := tx.QueryRow(ctx, `INSERT INTO taxpayer_account
		(registration_reference, tax_type, currency, taxpayer_reference)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (registration_reference, tax_type, currency) DO NOTHING
		RETURNING id, account_reference, revision, taxpayer_reference`,
		key.Registration, key.TaxType, key.Currency, taxpayer).
		Scan(&account.ID, &account.Reference, &account.Revision, &owner)
	if errors.Is(err, pgx.ErrNoRows) {
		// A competing insert may have committed while we waited on the unique
		// key. A separate statement gets a fresh READ COMMITTED snapshot.
		err = tx.QueryRow(ctx, `SELECT id, account_reference, revision, taxpayer_reference
			FROM taxpayer_account WHERE registration_reference = $1 AND tax_type = $2 AND currency = $3`,
			key.Registration, key.TaxType, key.Currency).
			Scan(&account.ID, &account.Reference, &account.Revision, &owner)
	}
	if err != nil {
		return TaxpayerAccount{}, fmt.Errorf("find or open taxpayer account: %w", err)
	}
	if owner != taxpayer {
		return TaxpayerAccount{}, ErrAccountTaxpayerMismatch
	}
	return account, nil
}
