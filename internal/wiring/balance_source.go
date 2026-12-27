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

// BalanceSourceEnv names the setting that selects who answers the registry's
// balance question.
const BalanceSourceEnv = "CIVICLEVY_BALANCE_SOURCE"

// BalanceSource names the source of the registry's balance answers.
type BalanceSource string

const (
	// BalanceSourceLocal keeps the registry's local snapshot adapter.
	BalanceSourceLocal BalanceSource = ""
	// BalanceSourceAccounting answers from the Accounting journal balance query.
	BalanceSourceAccounting BalanceSource = "accounting"
)

func resolveBalanceSource(getenv func(string) string) (BalanceSource, error) {
	source := BalanceSource(envOr(getenv, BalanceSourceEnv, ""))
	switch source {
	case BalanceSourceLocal, BalanceSourceAccounting:
		return source, nil
	default:
		return "", fmt.Errorf("configure balance source: unsupported source %q", source)
	}
}

func resolveBuildBalanceSource(config buildOptions, getenv func(string) string) (BalanceSource, error) {
	if _, err := resolveFilingMode(config.filingMode, getenv); err != nil {
		return "", err
	}
	return resolveBalanceSource(getenv)
}

// withBalancePort selects the registry's balance adapter. The default leaves
// the local snapshot adapter in place; accounting replaces it without a
// fallback to the pushed snapshots.
func withBalancePort(opts []registration.Option, source BalanceSource,
	st *store.Store, pack *countrypack.Pack,
) []registration.Option {
	if source != BalanceSourceAccounting {
		return opts
	}
	return append(opts, registration.WithBalancePort(newAccountingBalanceAdapter(st, pack)))
}

// accountingBalanceAdapter implements the registry's BalancePort over the
// Accounting balance snapshot query. It never consults pushed snapshots.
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
