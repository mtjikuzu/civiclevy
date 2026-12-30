package wiring

import paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"

// localPayeeVerifier returns the in-process payee verifier used until a real
// provider is configured. It answers none for checks without seeded outcomes.
func localPayeeVerifier() paymentsmodule.PayeeVerifier {
	return paymentsmodule.NewLocalPayeeVerifier()
}
