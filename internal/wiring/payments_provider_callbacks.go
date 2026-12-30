package wiring

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/server"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// PaymentProviderCallbackKeysEnv maps each configured payment provider to its
// callback signing secret as a JSON object of provider codes to secrets.
const PaymentProviderCallbackKeysEnv = "CIVICLEVY_PAYMENT_PROVIDER_CALLBACK_KEYS"

func paymentProviderSecrets(getenv func(string) string) (map[string]string, error) {
	raw := envOr(getenv, PaymentProviderCallbackKeysEnv, "")
	if raw == "" {
		return nil, nil
	}
	var secrets map[string]string
	if err := json.Unmarshal([]byte(raw), &secrets); err != nil {
		return nil, fmt.Errorf("configure Payments provider callbacks: %s must be a JSON object of provider secrets", PaymentProviderCallbackKeysEnv)
	}
	for provider, secret := range secrets {
		if strings.TrimSpace(provider) == "" || strings.TrimSpace(secret) == "" {
			return nil, fmt.Errorf("configure Payments provider callbacks: provider and secret must be non-empty")
		}
	}
	return secrets, nil
}

func paymentsProviderCallbackRoutes(st *store.Store, pack *countrypack.Pack, c clock.Clock,
	secrets map[string]string,
) []server.Option {
	if st == nil || pack == nil || c == nil {
		return nil
	}
	handler := paymentsmodule.NewProviderCallbackHandler(st, pack, c, secrets)
	return []server.Option{server.WithPublicRoute(paymentsmodule.ProviderCallbacksPath, handler)}
}
