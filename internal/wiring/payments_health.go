package wiring

import (
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/server"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func paymentHealthRoutes(st *store.Store, pack *countrypack.Pack, c clock.Clock,
	lines paymentsmodule.BankLineBacklog,
) []server.Option {
	if st == nil || pack == nil || c == nil || lines == nil {
		return nil
	}
	handler := paymentsmodule.NewPaymentHealthHandler(st, pack, c, lines)
	return []server.Option{server.WithRoute(paymentsmodule.PaymentHealthPath, handler)}
}
