package countrypack

import "testing"

const (
	payoutsPayingAccountSetting   = "payments.payouts.payingAccount"
	payoutsFileCurrencySetting    = "payments.payouts.fileCurrency"
	payoutsMaxInstructionsSetting = "payments.payouts.maxInstructions"
	payoutsMaxAmountSetting       = "payments.payouts.maxAmount"
)

func TestReferencePackSetsPayoutFilePolicy(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	policy := pack.Payments.Payouts
	if policy.PayingAccount != "XX00EXAMPLE0000000000" || policy.FileCurrency != "XXX" ||
		policy.MaxInstructions != 50 || policy.MaxAmount != "100000.00" {
		t.Fatalf("payments.payouts = %+v", policy)
	}
}

func TestPayoutsPolicyValidation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		field   string
		value   any
		setting string
	}{
		{"blank paying account", "payingAccount", " ", payoutsPayingAccountSetting},
		{"lowercase paying account", "payingAccount", "xx00example", payoutsPayingAccountSetting},
		{"long paying account", "payingAccount", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", payoutsPayingAccountSetting},
		{"short file currency", "fileCurrency", "XX", payoutsFileCurrencySetting},
		{"lowercase file currency", "fileCurrency", "xxx", payoutsFileCurrencySetting},
		{"zero max instructions", "maxInstructions", 0, payoutsMaxInstructionsSetting},
		{"huge max instructions", "maxInstructions", maxPayoutInstructions + 1, payoutsMaxInstructionsSetting},
		{"invalid max amount", "maxAmount", "ten", payoutsMaxAmountSetting},
		{"zero max amount", "maxAmount", "0.00", payoutsMaxAmountSetting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, func(m map[string]any) {
				obj(obj(m, "payments"), "payouts")[tc.field] = tc.value
			})
			assertNamedFailure(t, err, tc.setting, "")
		})
	}
}

func TestPayoutsPolicyAcceptsBoundaryValues(t *testing.T) {
	t.Parallel()
	pack, err := loadMutated(t, func(m map[string]any) {
		payouts := obj(obj(m, "payments"), "payouts")
		payouts["payingAccount"] = "A1"
		payouts["maxInstructions"] = maxPayoutInstructions
		payouts["maxAmount"] = "0.01"
	})
	if err != nil {
		t.Fatal(err)
	}
	if pack.Payments.Payouts.MaxInstructions != maxPayoutInstructions ||
		pack.Payments.Payouts.PayingAccount != "A1" {
		t.Fatalf("payments.payouts = %+v", pack.Payments.Payouts)
	}
}
