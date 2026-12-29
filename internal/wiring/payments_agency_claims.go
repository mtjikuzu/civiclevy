package wiring

import (
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/server"
)

// agencyClaimRoutes mounts the agency claim routes only when the country pack
// enables payments.refunds.agencyOffsets. A disabled pack leaves no agency
// claim route in the served route inventory.
func agencyClaimRoutes(pack *countrypack.Pack, services *Services) []server.Option {
	if pack == nil || !pack.AgencyOffsetsEnabled() {
		return nil
	}
	c := clock.Clock(clock.RealClock{})
	var st *paymentsmodule.Store
	if services != nil {
		if services.Clock != nil {
			c = services.Clock
		}
		st = services.PaymentsStore
	}
	service := paymentsmodule.NewAgencyClaimService(paymentsmodule.AgencyClaimDeps{
		Store: st, Pack: pack, Clock: c,
	})
	handler := paymentsmodule.NewAgencyClaimHandler(service)
	return []server.Option{
		server.WithRoute(paymentsmodule.AgencyClaimsPath, handler),
		server.WithRoute(paymentsmodule.AgencyClaimPath, handler),
		server.WithRoute(paymentsmodule.AgencyClaimDecisionPath, handler),
	}
}
