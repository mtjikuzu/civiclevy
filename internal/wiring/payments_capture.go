package wiring

import (
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/server"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func paymentRoutes(st *store.Store, pack *countrypack.Pack, c clock.Clock) []server.Option {
	if st == nil || pack == nil || c == nil {
		return nil
	}
	service := paymentsmodule.NewPaymentService(paymentsmodule.PaymentDeps{
		Store: st, Pack: pack, Clock: c,
	})
	handler := paymentsmodule.NewPaymentHandler(service)
	channels := paymentsmodule.NewPaymentChannelHandler(pack, c)
	return []server.Option{
		server.WithRoute(paymentsmodule.PaymentPath, handler),
		server.WithRoute(paymentsmodule.ParityChecksPath, handler),
		server.WithRoute(paymentsmodule.PaymentCancellationPath, handler),
		server.WithRoute(paymentsmodule.PaymentChannelsPath, channels),
	}
}
