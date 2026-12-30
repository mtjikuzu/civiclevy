package accounting

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// AccountReferenceQuery is Accounting's published lookup of one taxpayer
// account's registration, taxpayer and tax type for other modules.
type AccountReferenceQuery struct {
	Store *Store
}

// AccountReference is one taxpayer account's identity.
type AccountReference struct {
	AccountReference      string `json:"account_reference"`
	RegistrationReference string `json:"registration_reference"`
	TaxpayerReference     string `json:"taxpayer_reference"`
	TaxType               string `json:"tax_type"`
	Currency              string `json:"currency"`
}

// AccountReference reads one account's identity. An unknown account is not
// found and a missing store is unavailable.
func (q AccountReferenceQuery) AccountReference(ctx context.Context, account string,
) (AccountReference, error) {
	if q.Store == nil {
		return AccountReference{}, ErrBalanceUnavailable
	}
	account = strings.TrimSpace(account)
	if account == "" {
		return AccountReference{}, domain.ErrNotFound
	}
	var out AccountReference
	err := q.Store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `SELECT account_reference, registration_reference,
			taxpayer_reference, tax_type, currency
			FROM taxpayer_account WHERE account_reference = $1`, account).Scan(
			&out.AccountReference, &out.RegistrationReference,
			&out.TaxpayerReference, &out.TaxType, &out.Currency)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ErrNotFound
		}
		return err
	})
	if err != nil {
		return AccountReference{}, err
	}
	return out, nil
}
