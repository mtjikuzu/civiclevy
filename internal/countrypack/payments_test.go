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

func TestReferencePackSetsPaymentMatchingPatterns(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	patterns := pack.Payments.Matching.Patterns
	if len(patterns) != 2 {
		t.Fatalf("payments.matching.patterns = %d, want 2", len(patterns))
	}
	wantKinds := []string{ReferenceKindISO11649, ReferenceKindDomesticMod97}
	for i, pattern := range patterns {
		if pattern.Kind != wantKinds[i] {
			t.Errorf("patterns[%d].kind = %q, want %q", i, pattern.Kind, wantKinds[i])
		}
		if pattern.Pattern == "" {
			t.Errorf("patterns[%d].pattern is empty", i)
		}
	}
}

func TestPaymentMatchingRefusesInvalidPatterns(t *testing.T) {
	t.Parallel()
	patternsOf := func(m map[string]any) []any {
		return arr(obj(obj(m, "payments"), "matching"), "patterns")
	}
	firstPattern := func(m map[string]any) map[string]any {
		return patternsOf(m)[0].(map[string]any)
	}
	cases := []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"missing matching", func(m map[string]any) { delete(obj(m, "payments"), "matching") }},
		{"missing patterns", func(m map[string]any) {
			delete(obj(obj(m, "payments"), "matching"), "patterns")
		}},
		{"empty patterns", func(m map[string]any) {
			obj(obj(m, "payments"), "matching")["patterns"] = []any{}
		}},
		{"unknown kind", func(m map[string]any) {
			firstPattern(m)["kind"] = "other"
		}},
		{"empty pattern", func(m map[string]any) {
			firstPattern(m)["pattern"] = "  "
		}},
		{"invalid regex", func(m map[string]any) {
			firstPattern(m)["pattern"] = "["
		}},
		{"matches empty", func(m map[string]any) {
			firstPattern(m)["pattern"] = "[0-9]*"
		}},
		{"duplicate pattern", func(m map[string]any) {
			patterns := patternsOf(m)
			patterns = append(patterns, patterns[0])
			obj(obj(m, "payments"), "matching")["patterns"] = patterns
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, tc.mutate)
			assertNamedFailure(t, err, "payments.matching.patterns", "")
		})
	}
}
