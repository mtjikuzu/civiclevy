package wiring

import (
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/server"
)

// cashOfficeRoutes mounts the cash office routes only when the country pack
// enables the cash office. A disabled pack leaves no cash office route in the
// served route inventory.
func cashOfficeRoutes(pack *countrypack.Pack, services *Services) []server.Option {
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
	return []server.Option{
		server.WithRoute(paymentsmodule.CashOfficePaymentsPath,
			paymentsmodule.NewCashOfficeHandler(db, pack, c)),
	}
}
