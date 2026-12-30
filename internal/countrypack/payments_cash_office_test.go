package countrypack

import "testing"

const (
	coSetting   = "payments.cashOffice"
	coCash      = "cash"
	coCheque    = "cheque"
	coCard      = "card"
	coSunsetEnd = "2030-12-31"
)

func coPolicy(m map[string]any) map[string]any {
	return obj(obj(m, "payments"), "cashOffice")
}

func coModes(m map[string]any) map[string]any {
	return obj(coPolicy(m), "modes")
}

func coMode(m map[string]any, mode string) map[string]any {
	return obj(coModes(m), mode)
}

func TestReferencePackDisablesCashOfficeAndKeepsGenericPolicy(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	policy := pack.Payments.CashOffice
	if policy.Enabled || pack.CashOfficeEnabled() {
		t.Fatal("reference pack cash office is enabled")
	}
	assertCashOfficeModes(t, pack)
	assertCashOfficeDishonourReasons(t, pack)
	if policy.StrikeLimit != 3 || policy.StrikeWindowDays != 30 {
		t.Fatalf("strike policy = %d/%d, want 3/30", policy.StrikeLimit, policy.StrikeWindowDays)
	}
	if pack.CashOfficeRecoveryCode() != "recovery" || pack.CashOfficeSurplusCode() != "surplus" {
		t.Fatalf("cash office codes = %q/%q, want recovery/surplus",
			pack.CashOfficeRecoveryCode(), pack.CashOfficeSurplusCode())
	}
}

func assertCashOfficeModes(t *testing.T, pack *Pack) {
	t.Helper()
	for _, mode := range []string{coCash, coCheque, coCard} {
		sunset, ok := pack.CashOfficeModeSunsetDay(mode)
		if !ok || sunset != coSunsetEnd {
			t.Errorf("cash office mode %q sunset = %q, %t; want %q, true", mode, sunset, ok, coSunsetEnd)
		}
	}
}

func assertCashOfficeDishonourReasons(t *testing.T, pack *Pack) {
	t.Helper()
	for _, reason := range pack.Payments.CashOffice.DishonourReasons {
		if reason == "" || !pack.HasCashOfficeDishonourReason(reason) {
			t.Errorf("dishonour reason %q missing from pack", reason)
		}
	}
	if pack.HasCashOfficeDishonourReason("unknown") {
		t.Fatal("unknown dishonour reason resolved")
	}
}

func TestCashOfficeIsOptionalAndDisabledByDefault(t *testing.T) {
	t.Parallel()
	pack, err := loadMutated(t, func(m map[string]any) {
		delete(obj(m, "payments"), "cashOffice")
	})
	if err != nil {
		t.Fatalf("pack without cashOffice = %v", err)
	}
	if pack.CashOfficeEnabled() {
		t.Fatal("absent cash office enabled")
	}
	if pack.CashOfficeModePastSunset(coCheque, "2031-01-01") {
		t.Fatal("absent cash office refused a mode")
	}
}

func TestCashOfficeRejectsInvalidConfiguration(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		setting string
		mutate  func(map[string]any)
	}{
		{"missing mode", coSetting + ".modes", func(m map[string]any) { delete(coModes(m), coCard) }},
		{"unknown mode", coSetting + ".modes", func(m map[string]any) { coModes(m)["crypto"] = map[string]any{} }},
		{"invalid sunset day", coSetting + ".modes.cheque.sunsetDay", func(m map[string]any) {
			coMode(m, coCheque)["sunsetDay"] = "bad"
		}},
		{"missing dishonour reasons", coSetting + ".dishonourReasons", func(m map[string]any) {
			coPolicy(m)["dishonourReasons"] = []any{}
		}},
		{"invalid dishonour reason", coSetting + ".dishonourReasons", func(m map[string]any) {
			coPolicy(m)["dishonourReasons"] = []any{"Not A Code"}
		}},
		{"duplicate dishonour reason", coSetting + ".dishonourReasons", func(m map[string]any) {
			reason := arr(coPolicy(m), "dishonourReasons")[0]
			coPolicy(m)["dishonourReasons"] = []any{reason, reason}
		}},
		{"zero strike limit", coSetting + ".strikeLimit", func(m map[string]any) {
			coPolicy(m)["strikeLimit"] = 0
		}},
		{"zero strike window", coSetting + ".strikeWindowDays", func(m map[string]any) {
			coPolicy(m)["strikeWindowDays"] = 0
		}},
		{"missing recovery code", coSetting + ".recoveryCode", func(m map[string]any) {
			coPolicy(m)["enabled"] = true
			delete(coPolicy(m), "recoveryCode")
		}},
		{"missing surplus code", coSetting + ".surplusCode", func(m map[string]any) {
			coPolicy(m)["enabled"] = true
			delete(coPolicy(m), "surplusCode")
		}},
		{"unknown recovery code", coSetting + ".recoveryCode", func(m map[string]any) {
			coPolicy(m)["enabled"] = true
			coPolicy(m)["recoveryCode"] = "missing"
		}},
		{"unknown surplus code", coSetting + ".surplusCode", func(m map[string]any) {
			coPolicy(m)["enabled"] = true
			coPolicy(m)["surplusCode"] = "missing"
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, tc.mutate)
			assertNamedFailure(t, err, tc.setting, "")
		})
	}
}

func TestCashOfficeAcceptsModesWithoutSunsetWhenEnabled(t *testing.T) {
	t.Parallel()
	if _, err := loadMutated(t, func(m map[string]any) {
		coPolicy(m)["enabled"] = true
		delete(coMode(m, coCard), "sunsetDay")
	}); err != nil {
		t.Fatalf("enabled cash office without card sunset = %v", err)
	}
}

func TestCashOfficeModePastSunsetBoundaries(t *testing.T) {
	t.Parallel()
	pack, err := loadMutated(t, func(m map[string]any) {
		coPolicy(m)["enabled"] = true
		coMode(m, coCash)["sunsetDay"] = "2026-01-31"
		delete(coMode(m, coCard), "sunsetDay")
	})
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		mode string
		day  string
		want bool
	}{
		{"before sunset", coCash, "2026-01-30", false},
		{"sunset day excluded", coCash, "2026-01-31", true},
		{"after sunset", coCash, "2026-02-01", true},
		{"open ended mode", coCard, "2035-12-31", false},
		{"unknown mode", "crypto", "2035-12-31", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := pack.CashOfficeModePastSunset(tc.mode, tc.day); got != tc.want {
				t.Fatalf("CashOfficeModePastSunset(%q, %q) = %t, want %t", tc.mode, tc.day, got, tc.want)
			}
		})
	}
}

func TestCashOfficeAccessorsHandleDisabledAndNilPack(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	if pack.CashOfficeModePastSunset(coCheque, "2031-01-01") {
		t.Fatal("disabled cash office refused a mode")
	}
	var missing *Pack
	if missing.CashOfficeEnabled() {
		t.Fatal("nil pack enabled cash office")
	}
	if _, ok := missing.CashOfficeModeSunsetDay(coCash); ok {
		t.Fatal("nil pack returned a sunset day")
	}
	if missing.CashOfficeModePastSunset(coCash, "2031-01-01") || missing.HasCashOfficeDishonourReason("insufficient_funds") {
		t.Fatal("nil pack answered cash office queries")
	}
	if missing.CashOfficeRecoveryCode() != "" || missing.CashOfficeSurplusCode() != "" {
		t.Fatal("nil pack returned cash office codes")
	}
}
