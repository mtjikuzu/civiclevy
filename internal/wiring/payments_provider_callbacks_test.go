package wiring

import (
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func TestPaymentProviderSecretsFromEnvironment(t *testing.T) {
	t.Parallel()
	secrets, err := paymentProviderSecrets(func(key string) string {
		if key == PaymentProviderCallbackKeysEnv {
			return `{"example_bank":"example-key","example_card":"other-key"}`
		}
		return ""
	})
	if err != nil || len(secrets) != 2 || secrets["example_bank"] != "example-key" {
		t.Fatalf("secrets = %v, %v", secrets, err)
	}
	if got, err := paymentProviderSecrets(func(string) string { return "" }); err != nil || got != nil {
		t.Fatalf("empty secrets = %v, %v", got, err)
	}
	for _, raw := range []string{"not json", `[]`, `{"":"key"}`, `{"example_bank":" "}`} {
		_, err := paymentProviderSecrets(func(key string) string {
			if key == PaymentProviderCallbackKeysEnv {
				return raw
			}
			return ""
		})
		if err == nil || !strings.Contains(err.Error(), "configure Payments provider callbacks") {
			t.Fatalf("raw %q error = %v", raw, err)
		}
	}
}

func TestPaymentsProviderCallbackRoutesRequireDependencies(t *testing.T) {
	t.Parallel()
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	pack := &countrypack.Pack{Payments: countrypack.PaymentsPolicy{
		Channels: []countrypack.PaymentChannel{{Code: "bank_transfer", Provider: "example_bank"}},
	}}
	if routes := paymentsProviderCallbackRoutes(nil, pack, c, nil); routes != nil {
		t.Fatalf("routes without store = %v", routes)
	}
	if routes := paymentsProviderCallbackRoutes(&store.Store{}, nil, c, nil); routes != nil {
		t.Fatalf("routes without pack = %v", routes)
	}
	if routes := paymentsProviderCallbackRoutes(&store.Store{}, pack, nil, nil); routes != nil {
		t.Fatalf("routes without clock = %v", routes)
	}
	if routes := paymentsProviderCallbackRoutes(&store.Store{}, pack, c, nil); len(routes) != 1 {
		t.Fatalf("routes = %d, want 1", len(routes))
	}
}
