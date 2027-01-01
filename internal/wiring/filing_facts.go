package wiring

import (
	"context"
	"errors"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

var _ payments.FilingFacts = (*FilingFacts)(nil)

// FilingFacts adapts Filing's published obligations and return facts for
// Payments.
type FilingFacts struct {
	query   *filing.OutstandingReturnsQuery
	returns *filing.ReturnFactsQuery
}

// NewFilingFacts builds the filing facts adapter from Filing's runtime store.
func NewFilingFacts(st *store.Store) *FilingFacts {
	return &FilingFacts{
		query:   &filing.OutstandingReturnsQuery{Store: st},
		returns: &filing.ReturnFactsQuery{Store: st},
	}
}

// WithFilingFactsForTest replaces the Filing facts port used by Payments so a
// test can control when filing facts are available. Production builds use the
// real adapter.
func WithFilingFactsForTest(facts payments.FilingFacts) BuildOption {
	requireTestBinary(testing.Testing(), "filing facts doubles")
	return func(o *buildOptions) { o.filingFacts = facts }
}

// requireTestBinary panics when a test-only seam is used outside a test binary.
func requireTestBinary(inTest bool, what string) {
	if !inTest {
		panic(what + " require a test binary")
	}
}

func (o buildOptions) paymentsFilingFacts() payments.FilingFacts {
	if o.filingFacts != nil {
		return o.filingFacts
	}
	return NewFilingFacts(o.filingStore)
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

// ReturnFacts returns the declared turnover and VAT of every distinct return
// version in query.Returns, summed in minor units. A missing form field is
// reported as absent instead of zero.
func (f *FilingFacts) ReturnFacts(ctx context.Context,
	query payments.FilingReturnQuery,
) (payments.FilingReturnFacts, error) {
	if err := ctx.Err(); err != nil {
		return payments.FilingReturnFacts{}, err
	}
	if f == nil || f.returns == nil {
		return payments.FilingReturnFacts{}, errors.New("filing facts returns unavailable")
	}
	var out payments.FilingReturnFacts
	seen := make(map[payments.ReturnVersionRef]bool, len(query.Returns))
	for _, ref := range query.Returns {
		if seen[ref] {
			continue
		}
		seen[ref] = true
		facts, err := f.returns.ReturnVersionFacts(ctx, query.Taxpayer, query.TaxType,
			ref.ReturnReference, ref.Version)
		if errors.Is(err, domain.ErrNotFound) {
			continue
		}
		if err != nil {
			return payments.FilingReturnFacts{}, err
		}
		out.Found = true
		addReturnMinor(&out.DeclaredTurnoverMinor, &out.HasDeclaredTurnover, facts.DeclaredTurnoverMinor)
		addReturnMinor(&out.InputVATMinor, &out.HasInputVAT, facts.InputVATMinor)
		addReturnMinor(&out.OutputVATMinor, &out.HasOutputVAT, facts.OutputVATMinor)
	}
	return out, nil
}

func addReturnMinor(total *int64, present *bool, value *int64) {
	if value == nil {
		return
	}
	*total += *value
	*present = true
}
