package wiring

import (
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/server"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func senderFamilyRoutes(paymentsStore, accountingStore *store.Store,
	pack *countrypack.Pack, c clock.Clock,
) []server.Option {
	if paymentsStore == nil || accountingStore == nil || pack == nil || c == nil {
		return nil
	}
	ledger := NewLedgerFacts(accountingStore, pack)
	service := paymentsmodule.NewSenderFamilyService(paymentsmodule.SenderFamilyDeps{
		Store: paymentsStore, Clock: c, Ledger: ledger, PlanLedger: ledger,
		RefundLedger: ledger, Pack: pack,
	})
	handler := paymentsmodule.NewSenderFamilyHandler(service)
	return []server.Option{
		server.WithRoute(paymentsmodule.SenderFamiliesPath, handler),
		server.WithRoute(paymentsmodule.SenderFamilyAdoptionsPath, handler),
		server.WithRoute(paymentsmodule.SenderFamilyTakeoverPath, handler),
	}
}
