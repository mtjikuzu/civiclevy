package wiring

import (
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/server"
)

// counterPaymentRoutes mounts counter payment recording only when the country
// pack enables the cash office.
func counterPaymentRoutes(pack *countrypack.Pack, services *Services) []server.Option {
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
	svc := paymentsmodule.NewCounterPaymentService(paymentsmodule.CounterPaymentDeps{
		Store: db, Pack: pack, Clock: c,
	})
	return []server.Option{
		server.WithRoute(paymentsmodule.CounterPaymentsPath,
			paymentsmodule.NewCounterPaymentHandler(svc)),
	}
}
