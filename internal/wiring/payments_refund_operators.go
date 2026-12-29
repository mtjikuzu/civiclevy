package wiring

import (
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/server"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func refundOperatorRoutes(st *store.Store, pack *countrypack.Pack, c clock.Clock) []server.Option {
	if st == nil || pack == nil || c == nil {
		return nil
	}
	service := paymentsmodule.NewRefundOperatorService(paymentsmodule.RefundOperatorDeps{
		Store: st, Pack: pack, Clock: c,
	})
	handler := paymentsmodule.NewRefundOperatorHandler(service)
	return []server.Option{
		server.WithRoute(paymentsmodule.RefundOperatorsPath, handler),
		server.WithRoute(paymentsmodule.RefundOperatorPath, handler),
	}
}
