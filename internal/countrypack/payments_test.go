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

func TestReferencePackMapsGenericRevenueCodes(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	for code, want := range map[string]string{"fees": "4130", "fines": "4120", "interest": "4110", "other": "4100"} {
		if got, ok := pack.RevenueAccount(code); !ok || got != want {
			t.Errorf("RevenueAccount(%q) = %q, %t; want %q, true", code, got, ok, want)
		}
		if got, ok := pack.RevenueCodeAccount(code); !ok || got != want {
			t.Errorf("RevenueCodeAccount(%q) = %q, %t; want %q, true", code, got, ok, want)
		}
	}
	if _, ok := pack.RevenueAccount("unknown"); ok {
		t.Fatal("unknown revenue code resolved")
	}
	var missing *Pack
	if _, ok := missing.RevenueAccount("fees"); ok {
		t.Fatal("nil pack resolved a revenue code")
	}
}

func TestRevenueCodesAreOptionalAndValidated(t *testing.T) {
	t.Parallel()
	if _, err := loadMutated(t, func(m map[string]any) { delete(obj(m, "payments"), "revenueCodes") }); err != nil {
		t.Fatalf("absent revenueCodes = %v", err)
	}
	for _, tc := range []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"empty code", func(m map[string]any) {
			obj(obj(m, "payments"), "revenueCodes")[""] = "4130"
		}},
		{"spaced code", func(m map[string]any) {
			obj(obj(m, "payments"), "revenueCodes")["fee code"] = "4130"
		}},
		{"unknown account", func(m map[string]any) {
			obj(obj(m, "payments"), "revenueCodes")["fees"] = "9999"
		}},
		{"asset account", func(m map[string]any) {
			obj(obj(m, "payments"), "revenueCodes")["fees"] = "1100"
		}},
		{"inactive revenue", func(m map[string]any) {
			accounting := obj(m, "accounting")
			accounting["chart"] = append(arr(accounting, "chart"), map[string]any{
				"code": "4190", "name": "Inactive example revenue", "parent": "4000", "level": 3,
				"class": "revenue", "normalSide": "credit", "gfsCode": "1", "active": false,
			})
			obj(obj(m, "payments"), "revenueCodes")["fees"] = "4190"
		}},
		{"taxpayer revenue", func(m map[string]any) {
			for _, raw := range arr(obj(m, "accounting"), "chart") {
				account := raw.(map[string]any)
				if account["code"] == "4130" {
					account["taxpayerLevel"] = true
				}
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, tc.mutate)
			assertNamedFailure(t, err, "payments.revenueCodes", "")
		})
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
