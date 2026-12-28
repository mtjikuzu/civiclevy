package countrypack

import (
	"strings"
	"testing"
)

func TestPaymentsSectionRejectsUnknownSetting(t *testing.T) {
	t.Parallel()
	_, err := loadMutated(t, func(m map[string]any) {
		m["payments"] = map[string]any{"refunds": map[string]any{}}
	})
	if err == nil || !strings.Contains(err.Error(), "refunds") {
		t.Fatalf("load = %v, want unknown payments setting error", err)
	}
}

func TestReferencePackSetsVerificationDepositLimit(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	if pack.Payments.VerificationDeposit.MaxAmount != "1.00" {
		t.Fatalf("payments.verificationDeposit.maxAmount = %q, want 1.00", pack.Payments.VerificationDeposit.MaxAmount)
	}
	if got, err := pack.VerificationDepositMaxMinor(); err != nil || got != 100 {
		t.Fatalf("VerificationDepositMaxMinor = %d, %v; want 100", got, err)
	}
	var missing *Pack
	if _, err := missing.VerificationDepositMaxMinor(); err == nil {
		t.Fatal("VerificationDepositMaxMinor on nil pack succeeded")
	}
}

func TestInvalidVerificationDepositLimitRefusesLoad(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"missing section", func(m map[string]any) { delete(obj(m, "payments"), "verificationDeposit") }},
		{"empty", func(m map[string]any) { obj(obj(m, "payments"), "verificationDeposit")["maxAmount"] = "" }},
		{"zero", func(m map[string]any) { obj(obj(m, "payments"), "verificationDeposit")["maxAmount"] = "0.00" }},
		{"negative", func(m map[string]any) { obj(obj(m, "payments"), "verificationDeposit")["maxAmount"] = "-1.00" }},
		{"malformed", func(m map[string]any) { obj(obj(m, "payments"), "verificationDeposit")["maxAmount"] = "abc" }},
		{"excess precision", func(m map[string]any) { obj(obj(m, "payments"), "verificationDeposit")["maxAmount"] = "1.001" }},
		{"grouped", func(m map[string]any) { obj(obj(m, "payments"), "verificationDeposit")["maxAmount"] = "1,000.00" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, tc.mutate)
			assertNamedFailure(t, err, "payments.verificationDeposit.maxAmount", "")
		})
	}
}
