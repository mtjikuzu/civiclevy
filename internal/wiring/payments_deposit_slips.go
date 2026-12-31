package wiring

import (
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/server"
)

// depositSlipRoutes mounts deposit slips and office day close only when the
// country pack enables the cash office.
func depositSlipRoutes(pack *countrypack.Pack, services *Services) []server.Option {
	if pack == nil || !pack.CashOfficeEnabled() {
		return nil
	}
	c := clock.Clock(clock.RealClock{})
	var db *paymentsmodule.Store
	if services != nil {
		if services.Clock != nil {
			c = services.Clock
		}
		db = services.PaymentsStore
	}
	handler := paymentsmodule.NewDepositSlipHandler(paymentsmodule.NewDepositSlipService(
		paymentsmodule.DepositSlipDeps{Store: db, Pack: pack, Clock: c}))
	return []server.Option{
		server.WithRoute(paymentsmodule.DepositSlipsPath, handler),
		server.WithRoute(paymentsmodule.DepositSlipDecisionPath, handler),
		server.WithRoute(paymentsmodule.DepositSlipBankReceiptPath, handler),
		server.WithRoute(paymentsmodule.CashOfficeDayClosePath, handler),
	}
}
