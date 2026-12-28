package accounting

import (
	"context"
	"encoding/base64"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

// ReservableAccountsQuery pages the accounts that have reservable credit so a
// daily job can walk them without holding every account at once.
type ReservableAccountsQuery struct {
	Store *Store
	Pack  *countrypack.Pack
}

// ReservableAccount is one account with reservable credit, carrying the
// taxpayer that owns it and the reservable credit of the single-account query.
type ReservableAccount struct {
	TaxpayerReference string           `json:"taxpayer_reference"`
	AccountReference  string           `json:"account_reference"`
	ReservableCredit  ReservableCredit `json:"reservable_credit"`
}

// ReservableAccountPage is one page of accounts and the opaque cursor for the
// next page. NextCursor is empty on the last page.
type ReservableAccountPage struct {
	Accounts   []ReservableAccount `json:"accounts"`
	NextCursor string              `json:"next_cursor,omitempty"`
}

// ReservableAccounts returns accounts with reservable credit in account
// reference order strictly after the opaque cursor. An account with no
// available unearmarked credit is left out.
func (q ReservableAccountsQuery) ReservableAccounts(ctx context.Context, cursor string, limit int) (ReservableAccountPage, error) {
	if q.Store == nil || q.Pack == nil || limit < 1 {
		return ReservableAccountPage{}, ErrBalanceUnavailable
	}
	after, err := decodeReservableCursor(cursor)
	if err != nil {
		return ReservableAccountPage{}, err
	}
	var page ReservableAccountPage
	err = q.Store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, balanceIsolation); err != nil {
			return err
		}
		var err error
		page, err = q.read(ctx, tx, after, limit)
		return err
	})
	if err != nil {
		return ReservableAccountPage{}, balanceFailure(err)
	}
	return page, nil
}

type reservableAccountRow struct {
	id                  int64
	taxpayer, reference string
}

func (q ReservableAccountsQuery) read(ctx context.Context, tx pgx.Tx, after string, limit int) (ReservableAccountPage, error) {
	rows, err := tx.Query(ctx, `SELECT a.id,a.taxpayer_reference,a.account_reference
		FROM taxpayer_account a
		WHERE a.currency=$1 AND a.account_reference COLLATE "C" > $2
		  AND EXISTS (SELECT FROM `+reservableLots+` WHERE c.account_id=a.id AND `+reservableLotFilter+`)
		ORDER BY a.account_reference COLLATE "C" LIMIT $3`,
		q.Pack.Currency, after, limit+1)
	if err != nil {
		return ReservableAccountPage{}, err
	}
	candidates, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (reservableAccountRow, error) {
		var candidate reservableAccountRow
		err := row.Scan(&candidate.id, &candidate.taxpayer, &candidate.reference)
		return candidate, err
	})
	if err != nil {
		return ReservableAccountPage{}, err
	}
	more := len(candidates) > limit
	if more {
		candidates = candidates[:limit]
	}
	page := ReservableAccountPage{Accounts: make([]ReservableAccount, 0, len(candidates))}
	for _, candidate := range candidates {
		credit, err := readReservableCredit(ctx, tx, q.Pack, candidate.id, candidate.reference, q.Pack.Currency)
		if err != nil {
			return ReservableAccountPage{}, err
		}
		page.Accounts = append(page.Accounts, ReservableAccount{
			TaxpayerReference: candidate.taxpayer,
			AccountReference:  candidate.reference,
			ReservableCredit:  credit,
		})
	}
	if more && len(page.Accounts) > 0 {
		page.NextCursor = encodeReservableCursor(page.Accounts[len(page.Accounts)-1].AccountReference)
	}
	return page, nil
}

func encodeReservableCursor(accountReference string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(accountReference))
}

func decodeReservableCursor(cursor string) (string, error) {
	if cursor == "" {
		return "", nil
	}
	decoded, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return "", ErrBalanceUnavailable
	}
	return string(decoded), nil
}
