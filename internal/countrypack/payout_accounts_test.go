package countrypack

import "testing"

func TestPaymentsPayoutAccountsScheme(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	if !pack.Payments.PayoutAccounts.MatchesIdentifier("PAYOUT000001") {
		t.Fatal("reference payout account scheme rejected a valid identifier")
	}
	if pack.Payments.PayoutAccounts.MatchesIdentifier("PAYOUT-1") {
		t.Fatal("reference payout account scheme accepted an invalid identifier")
	}
	for _, tc := range []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"missing", func(m map[string]any) { delete(obj(m, "payments"), "payoutAccounts") }},
		{"empty format", func(m map[string]any) {
			obj(obj(m, "payments"), "payoutAccounts")["format"] = map[string]any{}
		}},
		{"unsupported segment", func(m map[string]any) {
			obj(obj(obj(m, "payments"), "payoutAccounts"), "format")["segments"] = []any{
				map[string]any{"kind": "unknown", "length": 4},
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, tc.mutate)
			assertNamedFailure(t, err, "payments.payoutAccounts.format", "")
		})
	}
}
