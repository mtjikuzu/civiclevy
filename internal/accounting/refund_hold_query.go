package accounting

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// ReturnCreditQuery publishes the credit an assessment posted for one return
// version and whether an active verification hold stands on it.
type ReturnCreditQuery struct {
	Store *Store
	Pack  *countrypack.Pack
}

// ReturnCredit is the credit posted for one return version. Held reports an
// active verification hold on that credit.
type ReturnCredit struct {
	ReturnReference string `json:"return_reference"`
	Version         int    `json:"version"`
	CreditReference string `json:"credit_reference"`
	Held            bool   `json:"held"`
}

// ReturnCredit finds the latest credit posted for the return version. A
// restored version posts again under a new business reference, so the highest
// post sequence identifies its credit without any Filing restoration flag.
func (q ReturnCreditQuery) ReturnCredit(ctx context.Context, returnReference string, version int) (ReturnCredit, error) {
	if q.Store == nil || q.Pack == nil || strings.TrimSpace(returnReference) == "" || version < 1 {
		return ReturnCredit{}, ErrBalanceUnavailable
	}
	result := ReturnCredit{ReturnReference: returnReference, Version: version}
	versionLabel := "v" + strconv.Itoa(version)
	err := q.Store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, balanceIsolation); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT c.credit_reference,
			EXISTS (SELECT FROM accounting.hold h WHERE h.credit_id=c.id AND h.state='active')
			FROM credit c
			WHERE c.origin='assessment'
			  AND split_part(c.origin_reference,'/',1)=$1
			  AND split_part(c.origin_reference,'/',2)=$2
			  AND split_part(c.origin_reference,'/',3)='post'
			  AND array_length(string_to_array(c.origin_reference,'/'),1)=4
			  AND split_part(c.origin_reference,'/',4) ~ '^[1-9][0-9]*$'
			ORDER BY split_part(c.origin_reference,'/',4)::bigint DESC,c.id DESC
			LIMIT 1`, returnReference, versionLabel).Scan(&result.CreditReference, &result.Held)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return ReturnCredit{}, domain.ErrNotFound
	}
	if err != nil {
		return ReturnCredit{}, balanceFailure(err)
	}
	return result, nil
}
