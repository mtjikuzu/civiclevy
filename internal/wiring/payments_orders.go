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
			Number:             item.Number,
			LiabilityReference: item.LiabilityReference,
			DueDate:            item.DueDate,
			Amount:             item.Amount,
			State:              item.State,
		})
	}
	return out
}

var _ paymentsmodule.PaymentOrderAccountFacts = paymentOrderAccountFacts{}

type paymentOrderAccountFacts struct {
	query accounting.AccountReferenceQuery
}

func (f paymentOrderAccountFacts) PaymentOrderAccount(ctx context.Context,
	account string,
) (paymentsmodule.PaymentOrderAccountFact, error) {
	if err := ctx.Err(); err != nil {
		return paymentsmodule.PaymentOrderAccountFact{}, err
	}
	item, err := f.query.AccountReference(ctx, account)
	if err != nil {
		return paymentsmodule.PaymentOrderAccountFact{}, err
	}
	return paymentsmodule.PaymentOrderAccountFact{
		AccountReference: item.AccountReference, RegistrationReference: item.RegistrationReference,
		TaxpayerReference: item.TaxpayerReference, TaxType: item.TaxType, Currency: item.Currency,
	}, nil
}

func paymentOrderRoutes(st, accountingStore *store.Store,
	pack *countrypack.Pack, c clock.Clock, registry paymentsmodule.RegistryFacts,
) []server.Option {
	if st == nil || pack == nil || c == nil || registry == nil {
		return nil
	}
	options := []paymentsmodule.PaymentOrderOption{paymentsmodule.WithPaymentInitiator(paymentsmodule.LocalPaymentInitiator{})}
	if accountingStore != nil {
		options = append(options, paymentsmodule.WithPaymentOrderPlanFacts(
			paymentOrderPlanFacts{query: accounting.PlanFactsQuery{Store: accountingStore, Pack: pack}}))
		options = append(options, paymentsmodule.WithPaymentOrderAccountFacts(
			paymentOrderAccountFacts{query: accounting.AccountReferenceQuery{Store: accountingStore}}))
	}
	handler := paymentsmodule.NewPaymentOrderHandler(st, pack, c, registry, options...)
	return []server.Option{
		server.WithRoute(paymentsmodule.PaymentOrdersPath, handler),
		server.WithRoute(paymentsmodule.PaymentOrderPaymentPath, handler),
		server.WithRoute(paymentsmodule.PaymentOrderInitiationsPath, handler),
		server.WithRoute(paymentsmodule.PaymentOrderCancellationPath, handler),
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
