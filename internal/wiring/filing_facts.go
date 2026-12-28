package wiring

import (
	"context"
	"errors"

	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

var _ payments.FilingFacts = (*FilingFacts)(nil)

// FilingFacts adapts Filing's published obligations for Payments.
type FilingFacts struct {
	query *filing.OutstandingReturnsQuery
}

// NewFilingFacts builds the filing facts adapter from Filing's runtime store.
func NewFilingFacts(st *store.Store) *FilingFacts {
	return &FilingFacts{query: &filing.OutstandingReturnsQuery{Store: st}}
}

// OutstandingReturns lists the obligations due on or before query.Through that
// are not filed, cancelled or waived.
func (f *FilingFacts) OutstandingReturns(ctx context.Context,
	query payments.FilingQuery,
) ([]payments.OutstandingReturn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if f == nil || f.query == nil {
		return nil, errors.New("filing facts outstanding returns unavailable")
	}
	items, err := f.query.OutstandingReturns(ctx, query.Taxpayer, query.TaxType, query.Through)
	if err != nil {
		return nil, err
	}
	return paymentsOutstandingReturns(items), nil
}

func paymentsOutstandingReturns(items []filing.OutstandingReturn) []payments.OutstandingReturn {
	out := make([]payments.OutstandingReturn, 0, len(items))
	for _, item := range items {
		out = append(out, payments.OutstandingReturn(item))
	}
	return out
}
