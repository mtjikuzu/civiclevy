package wiring

import (
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/server"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func planRoutes(st, accountingStore, filingStore *store.Store,
	registry paymentsmodule.RegistryFacts, pack *countrypack.Pack, c clock.Clock,
) []server.Option {
	if st == nil || accountingStore == nil || filingStore == nil || registry == nil || pack == nil || c == nil {
		return nil
	}
	service := paymentsmodule.NewPlanService(paymentsmodule.PlanDeps{
		Store: st, Pack: pack, Clock: c,
		Ledger: NewLedgerFacts(accountingStore, pack),
		Filing: NewFilingFacts(filingStore), Registry: registry,
	})
	handler := paymentsmodule.NewPlanHandler(service)
	return []server.Option{
		server.WithRoute(paymentsmodule.PlansPath, handler),
		server.WithRoute(paymentsmodule.TaxpayerPlansPath, handler),
		server.WithRoute(paymentsmodule.PlanPath, handler),
		server.WithRoute(paymentsmodule.PlanSubmissionPath, handler),
		server.WithRoute(paymentsmodule.PlanDecisionPath, handler),
		server.WithRoute(paymentsmodule.PlanWithdrawalPath, handler),
		server.WithRoute(paymentsmodule.PlanTerminationsPath, handler),
		server.WithRoute(paymentsmodule.PlanTerminationDecisionPath, handler),
	}
}
