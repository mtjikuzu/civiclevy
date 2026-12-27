package wiring

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/registration"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// withBalancePort makes the Accounting journal the registry's only balance
// source. The registry never reads balances pushed to it: nothing in the
// service pushes one, and the registry's clearances and transfers need the
// answer the ledger gives at their own cutoff.
func withBalancePort(opts []registration.Option, st *store.Store, pack *countrypack.Pack) []registration.Option {
	return append(opts, registration.WithBalancePort(newAccountingBalanceAdapter(st, pack)))
}

// accountingBalanceAdapter implements the registry's BalancePort over the
// Accounting balance snapshot query.
type accountingBalanceAdapter struct {
	query accounting.BalanceQuery
}

func newAccountingBalanceAdapter(st *store.Store, pack *countrypack.Pack) *accountingBalanceAdapter {
	return &accountingBalanceAdapter{query: accounting.BalanceQuery{Store: st, Pack: pack}}
}

// Balance answers one registration's tax type balance from the journal. The
// registry applies its own identity and freshness validation to the result.
func (a *accountingBalanceAdapter) Balance(ctx context.Context, q registration.BalanceQuery) (registration.TaxTypeBalance, error) {
	if err := ctx.Err(); err != nil {
		return registration.TaxTypeBalance{}, err
	}
	b, err := a.query.Balance(ctx, accounting.AccountKey{
		Registration: q.Registration, TaxType: q.TaxType, Currency: q.Currency,
	}, q.Cutoff)
	if err != nil {
		if errors.Is(err, accounting.ErrBalanceIncomplete) {
			return registration.TaxTypeBalance{}, registration.ErrBalanceIncomplete
		}
		return registration.TaxTypeBalance{}, fmt.Errorf("%w: %w", registration.ErrBalanceUnavailable, err)
	}
	return registration.TaxTypeBalance{
		Registration:      b.Registration,
		TaxType:           b.TaxType,
		Currency:          b.Currency,
		Cutoff:            b.Cutoff,
		SourceRevision:    strconv.Itoa(b.Revision),
		Debit:             b.Debit,
		Credit:            b.Credit,
		ReservedCredit:    b.ReservedCredit,
		AvailableCredit:   b.AvailableCredit,
		ActivePlan:        b.ActivePlan,
		Amount:            b.Amount,
		Kind:              b.Kind,
		Unpaid:            b.Unpaid,
		PaymentNoticeDate: b.PaymentNoticeDate,
		NotYetDue:         b.NotYetDue,
	}, nil
}
