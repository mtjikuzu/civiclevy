package wiring

import (
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/server"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func paymentsReportRoutes(st *store.Store, pack *countrypack.Pack, c clock.Clock) []server.Option {
	if st == nil || pack == nil || c == nil {
		return nil
	}
	h := paymentsmodule.NewReportHandler(st, pack, c)
	return []server.Option{server.WithRoute(paymentsmodule.ReportsPath, h)}
}
