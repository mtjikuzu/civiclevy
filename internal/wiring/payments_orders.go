package wiring

import (
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/server"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func paymentOrderRoutes(st *store.Store, pack *countrypack.Pack, c clock.Clock,
	registry paymentsmodule.RegistryFacts,
) []server.Option {
	if st == nil || pack == nil || c == nil || registry == nil {
		return nil
	}
	handler := paymentsmodule.NewPaymentOrderHandler(st, pack, c, registry)
	return []server.Option{
		server.WithRoute(paymentsmodule.PaymentOrderPath, handler),
		server.WithRoute(paymentsmodule.AccountPaymentOrdersPath, handler),
	}
}
