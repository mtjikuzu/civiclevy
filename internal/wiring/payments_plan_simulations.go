package wiring

import (
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/server"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func planSimulationRoutes(accountingStore, filingStore *store.Store,
	registry paymentsmodule.RegistryFacts, pack *countrypack.Pack, c clock.Clock,
) []server.Option {
	if accountingStore == nil || filingStore == nil || registry == nil || pack == nil || c == nil {
		return nil
	}
	service := paymentsmodule.NewPlanSimulationService(paymentsmodule.PlanSimulationDeps{
		Pack: pack, Clock: c, Ledger: NewLedgerFacts(accountingStore, pack),
		Filing: NewFilingFacts(filingStore), Registry: registry,
	})
	handler := paymentsmodule.NewPlanSimulationHandler(service)
	return []server.Option{
		server.WithRoute(paymentsmodule.PlanSimulationsPath, handler),
	}
}
