package wiring

import (
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/server"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// tillRoutes mounts till creation and the till session lifecycle only when
// the country pack enables the cash office.
func tillRoutes(st *store.Store, pack *countrypack.Pack, c clock.Clock) []server.Option {
	if st == nil || pack == nil || c == nil || !pack.CashOfficeEnabled() {
		return nil
	}
	handler := paymentsmodule.NewTillHandler(paymentsmodule.NewTillService(
		paymentsmodule.TillDeps{Store: st, Pack: pack, Clock: c}))
	return []server.Option{
		server.WithRoute(paymentsmodule.TillsPath, handler),
		server.WithRoute(paymentsmodule.TillSessionsPath, handler),
		server.WithRoute(paymentsmodule.TillSessionOpeningPath, handler),
		server.WithRoute(paymentsmodule.TillSessionSuspensionPath, handler),
		server.WithRoute(paymentsmodule.TillSessionResumptionPath, handler),
		server.WithRoute(paymentsmodule.TillSessionClosePath, handler),
		server.WithRoute(paymentsmodule.TillSessionReconciliationPath, handler),
		server.WithRoute(paymentsmodule.TillSessionPath, handler),
	}
}
