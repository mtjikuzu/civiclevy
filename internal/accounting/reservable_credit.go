package accounting

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// ReservableCreditQuery publishes what a refund reservation reads for one
// account: the unearmarked credit lots from the credit_balance projection,
// split into lots free of a hold and lots under an active verification hold.
type ReservableCreditQuery struct {
	Store *Store
	Pack  *countrypack.Pack
}

// reservableLots and reservableLotFilter are the one definition of the credit
// lots a refund reservation can take. The reservation walk, the single-account
// query and the paged account query share them so they cannot drift.
const (
	reservableLots      = `credit c JOIN credit_balance b ON b.credit_id=c.id`
	reservableLotFilter = `c.earmark IS NULL AND b.available_minor>0`
)

// ReservableCredit is one account's credit that a refund reservation can take.
type ReservableCredit struct {
	AccountReference string                `json:"account_reference"`
	Currency         string                `json:"currency"`
	Reservable       string                `json:"reservable"`
	Free             string                `json:"free"`
	Held             string                `json:"held"`
	Credits          []ReservableCreditLot `json:"credits"`
}

// ReservableCreditLot is one unearmarked credit lot with a positive available
// balance. An assessment credit carries the return and version parsed from
// its business reference.
type ReservableCreditLot struct {
	CreditReference string `json:"credit_reference"`
	Amount          string `json:"amount"`
	Origin          string `json:"origin"`
	ReturnReference string `json:"return_reference,omitempty"`
	Version         int    `json:"version,omitempty"`
	Held            bool   `json:"held"`
}

// ReservableCredit reads the account's reservable credit without reserving or
// changing anything. It walks the same credit lots as refundCredits, so the
// answer and the reservation cannot disagree.
func (q ReservableCreditQuery) ReservableCredit(ctx context.Context, account string) (ReservableCredit, error) {
	if q.Store == nil || q.Pack == nil || strings.TrimSpace(account) == "" {
		return ReservableCredit{}, ErrBalanceUnavailable
	}
	var result ReservableCredit
	err := q.Store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, balanceIsolation); err != nil {
			return err
		}
		var accountID int64
		var reference, currency string
		err := tx.QueryRow(ctx, `SELECT id,account_reference,currency FROM taxpayer_account
			WHERE account_reference=$1 AND currency=$2`, account, q.Pack.Currency).
			Scan(&accountID, &reference, &currency)
		if err != nil {
			return err
		}
		result, err = readReservableCredit(ctx, tx, q.Pack, accountID, reference, currency)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return ReservableCredit{}, domain.ErrNotFound
	}
	if err != nil {
		return ReservableCredit{}, balanceFailure(err)
	}
	return result, nil
}

// readReservableCredit loads one account's reservable credit through the same
// credit lots a refund reservation reads.
func readReservableCredit(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack,
	accountID int64, accountReference, currency string,
) (ReservableCredit, error) {
	credits, err := refundCredits(ctx, tx, accountID)
	if err != nil {
		return ReservableCredit{}, err
	}
	result := ReservableCredit{AccountReference: accountReference, Currency: currency}
	err = result.load(pack, credits)
	return result, err
}

func (r *ReservableCredit) load(pack *countrypack.Pack, credits []refundCredit) error {
	r.Credits = make([]ReservableCreditLot, 0, len(credits))
	var free, held int64
	for _, credit := range credits {
		lot := ReservableCreditLot{
			CreditReference: credit.creditReference,
			Origin:          credit.origin,
			Held:            credit.held,
		}
		if credit.held {
			held += credit.available
		} else {
			free += credit.available
		}
		if credit.origin == assessmentCreditOrigin {
			returnRef, version, err := parseAssessmentPostReference(credit.originReference)
			if err != nil {
				return err
			}
			lot.ReturnReference, lot.Version = returnRef, version
		}
		if err := formatLedgerAmounts(pack, ledgerAmount{credit.available, &lot.Amount}); err != nil {
			return err
		}
		r.Credits = append(r.Credits, lot)
	}
	return formatLedgerAmounts(pack,
		ledgerAmount{free, &r.Free},
		ledgerAmount{held, &r.Held},
		ledgerAmount{free + held, &r.Reservable})
}

const (
	assessmentCreditOrigin = "assessment"
	assessmentPostKind     = "post"
)

// parseAssessmentPostReference reads the return and version from the handoff
// business reference <return>/v<version>/post/<sequence>. Only a post entry
// grants a credit.
func parseAssessmentPostReference(reference string) (string, int, error) {
	parts := strings.Split(reference, "/")
	if len(parts) != 4 || parts[0] == "" || parts[2] != assessmentPostKind {
		return "", 0, invalidAssessmentReference(reference)
	}
	version, versionOK := canonicalPositive(parts[1], "v")
	_, sequenceOK := canonicalPositive(parts[3], "")
	if !versionOK || !sequenceOK {
		return "", 0, invalidAssessmentReference(reference)
	}
	return parts[0], version, nil
}

func invalidAssessmentReference(reference string) error {
	return fmt.Errorf("invalid assessment business reference %q", reference)
}

func canonicalPositive(text, prefix string) (int, bool) {
	digits, found := strings.CutPrefix(text, prefix)
	if prefix == "" {
		digits = text
	} else if !found {
		return 0, false
	}
	value, err := strconv.Atoi(digits)
	if err != nil || value < 1 || strconv.Itoa(value) != digits {
		return 0, false
	}
	return value, true
}
