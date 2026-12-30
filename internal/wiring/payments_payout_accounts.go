package wiring

import (
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/server"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func payoutAccountRoutes(st *store.Store, pack *countrypack.Pack, c clock.Clock,
	registry paymentsmodule.RegistryFacts, stepUp paymentsmodule.StepUp,
	payeeVerifier paymentsmodule.PayeeVerifier,
) []server.Option {
	if st == nil || c == nil || registry == nil || stepUp == nil || payeeVerifier == nil {
		return nil
	}
	service := paymentsmodule.NewPayoutAccountService(paymentsmodule.PayoutAccountDeps{
		Store: st, Pack: pack, Clock: c, Registry: registry, StepUp: stepUp,
		PayeeVerifier: payeeVerifier,
	})
	handler := paymentsmodule.NewPayoutAccountHandler(service)
	return []server.Option{
		server.WithRoute(paymentsmodule.PayoutAccountsPath, handler),
		server.WithRoute(paymentsmodule.PayoutAccountPath, handler),
		server.WithRoute(paymentsmodule.PayoutAccountDisputePath, handler),
		server.WithRoute(paymentsmodule.PayoutAccountSuspensionLiftPath, handler),
		server.WithRoute(paymentsmodule.PayoutAccountVerificationPath, handler),
		server.WithRoute(paymentsmodule.PayoutAccountThirdPartyApprovalPath, handler),
		server.WithRoute(paymentsmodule.PayoutAccountLinksPath, handler),
		server.WithRoute(paymentsmodule.PayoutAccountLinkApprovalPath, handler),
		server.WithRoute(paymentsmodule.TaxpayerPayoutAccountsPath, handler),
	}
}
