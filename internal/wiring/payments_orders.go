package wiring

import (
	"context"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/server"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

var _ paymentsmodule.PaymentOrderPlanFacts = paymentOrderPlanFacts{}

type paymentOrderPlanFacts struct {
	query accounting.PlanFactsQuery
}

func (f paymentOrderPlanFacts) PlanInstalments(ctx context.Context,
	planReference string,
) ([]paymentsmodule.PlanInstalmentFact, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	items, err := f.query.PlanInstalments(ctx, planReference)
	if err != nil {
		return nil, err
	}
	return paymentsPlanInstalments(items), nil
}

func paymentsPlanInstalments(items []accounting.PlanInstalment) []paymentsmodule.PlanInstalmentFact {
	out := make([]paymentsmodule.PlanInstalmentFact, 0, len(items))
	for _, item := range items {
		out = append(out, paymentsmodule.PlanInstalmentFact{
			LiabilityReference: item.LiabilityReference,
			DueDate:            item.DueDate,
			Amount:             item.Amount,
			State:              item.State,
		})
	}
	return out
}

func paymentOrderRoutes(st, accountingStore *store.Store,
	pack *countrypack.Pack, c clock.Clock, registry paymentsmodule.RegistryFacts,
) []server.Option {
	if st == nil || pack == nil || c == nil || registry == nil {
		return nil
	}
	var options []paymentsmodule.PaymentOrderOption
	if accountingStore != nil {
		options = append(options, paymentsmodule.WithPaymentOrderPlanFacts(
			paymentOrderPlanFacts{query: accounting.PlanFactsQuery{Store: accountingStore, Pack: pack}}))
	}
	handler := paymentsmodule.NewPaymentOrderHandler(st, pack, c, registry, options...)
	return []server.Option{
		server.WithRoute(paymentsmodule.PaymentOrdersPath, handler),
		server.WithRoute(paymentsmodule.PaymentOrderPaymentPath, handler),
		server.WithRoute(paymentsmodule.PaymentOrderPath, handler),
		server.WithRoute(paymentsmodule.AccountPaymentOrdersPath, handler),
	}
}

func paymentReferenceRoutes(st *store.Store, pack *countrypack.Pack, c clock.Clock,
	registry paymentsmodule.RegistryFacts,
) []server.Option {
	if st == nil || pack == nil || c == nil || registry == nil {
		return nil
	}
	return []server.Option{
		server.WithPublicRoute(paymentsmodule.PaymentReferencePath,
			paymentsmodule.NewPaymentReferenceHandler(st, pack, c, registry)),
	}
}
