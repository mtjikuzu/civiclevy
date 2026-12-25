package wiring

import (
	"context"
	"fmt"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/registration"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func withFilingPreparePort(opts []registration.Option, mode FilingMode,
	st *store.Store, pack *countrypack.Pack, c clock.Clock,
) []registration.Option {
	if mode != FilingModeReal {
		return opts
	}
	return append(opts,
		registration.WithPrepareReturnsPort(newFilingPreparePort(st, pack, c)))
}

// filingPreparePort makes sure obligations exist in real Filing tables before
// the registry reads its readiness checks.
type filingPreparePort struct {
	store *store.Store
	pack  *countrypack.Pack
	clock clock.Clock
}

func newFilingPreparePort(st *store.Store, pack *countrypack.Pack,
	c clock.Clock,
) *filingPreparePort {
	return &filingPreparePort{store: st, pack: pack, clock: c}
}

func (p *filingPreparePort) requireReady(operation string) error {
	if p == nil || p.store == nil {
		return fmt.Errorf("filing %s store unavailable", operation)
	}
	if p.pack == nil {
		return fmt.Errorf("filing %s pack unavailable", operation)
	}
	return nil
}

func validatePrepareReturnsQuery(query registration.FilingQuery) error {
	if strings.TrimSpace(query.Taxpayer) == "" || strings.TrimSpace(query.TaxType) == "" {
		return fmt.Errorf("filing prepare returns query requires a taxpayer and tax type")
	}
	if !registration.ValidDay(query.Through) {
		return fmt.Errorf("filing prepare returns through date %q is invalid", query.Through)
	}
	if query.DueDate != "" && !registration.ValidDay(query.DueDate) {
		return fmt.Errorf("filing prepare returns due date %q is invalid", query.DueDate)
	}
	if query.PeriodThrough != "" && !registration.ValidDay(query.PeriodThrough) {
		return fmt.Errorf("filing prepare returns period through date %q is invalid",
			query.PeriodThrough)
	}
	return nil
}

// PrepareReturns makes sure real Filing obligations exist for the taxpayer's
// registrations of the tax type through query.Through and returns the ones it
// created. A stale or bootstrapping view is an error, never an empty answer.
func (p *filingPreparePort) PrepareReturns(ctx context.Context,
	query registration.FilingQuery,
) ([]registration.OutstandingReturn, error) {
	if err := p.requireReady("prepare returns"); err != nil {
		return nil, err
	}
	if err := validatePrepareReturnsQuery(query); err != nil {
		return nil, err
	}
	created, err := filing.PrepareObligations(ctx, p.store, p.pack, p.clock,
		filing.PrepareRequest{
			TaxpayerReference: query.Taxpayer,
			TaxType:           query.TaxType,
			Through:           query.Through,
		})
	if err != nil {
		return nil, fmt.Errorf("prepare filing returns for %s/%s: %w",
			query.Taxpayer, query.TaxType, err)
	}
	return preparedOutstandingReturns(created), nil
}

func preparedOutstandingReturns(
	created []filing.Obligation,
) []registration.OutstandingReturn {
	items := make([]registration.OutstandingReturn, 0, len(created))
	for _, obligation := range created {
		items = append(items, registration.OutstandingReturn{
			Obligation:  obligation.Reference,
			PeriodStart: obligation.PeriodStart,
			PeriodEnd:   obligation.PeriodEnd,
			DueDate:     obligation.EffectiveDueDate,
		})
	}
	return items
}
