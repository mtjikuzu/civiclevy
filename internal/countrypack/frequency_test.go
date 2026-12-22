package countrypack

import "testing"

func TestVATFrequencyGuards(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{{"quarterly", "monthly"}, {"monthly", "quarterly"}} {
		if d, ok := pack.VATFrequencyDecision(pair[0], pair[1]); !ok || d.Outcome != "commissioner" || d.PackVersion != pack.Edition || d.RuleID == "" {
			t.Fatal(d)
		}
	}
	for _, to := range []string{"monthly", "seasonal"} {
		if _, ok := pack.VATFrequencyDecision("monthly", to); ok {
			t.Fatal("unconfigured change allowed")
		}
	}
	if _, ok := pack.VATFrequencyDecision("quarterly", "monthly", WithGuardCostLimit(1)); ok {
		t.Fatal("cost limit ignored")
	}
	for _, field := range []string{"inputs", "approver", "guard"} {
		_, err := loadMutated(t, func(m map[string]any) {
			g := obj(obj(obj(m, "taxes"), "vat"), "frequencyGuard")
			if field == "guard" {
				obj(g, "guard")["expression"] = "requested + current"
				return
			}
			delete(g, field)
		})
		if err == nil {
			t.Errorf("accepted invalid %s", field)
		}
	}
}

func TestFrequencyGuardByTaxType(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	for _, code := range []string{"vat", "paye"} {
		d, ok := pack.FrequencyDecision(code, "monthly", "non_regular")
		if !ok || d.Type != code || d.Outcome != "commissioner" || d.PackVersion != pack.Edition || d.RuleID == "" {
			t.Fatalf("%s decision = %+v", code, d)
		}
	}
	for _, code := range []string{"income_tax", "unknown", "paye"} {
		if _, ok := pack.FrequencyDecision(code, "monthly", "quarterly"); ok {
			t.Errorf("%s inherited VAT guard", code)
		}
	}
}

func TestInvalidCatalogueFrequencyGuard(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"standard", "approver", "inputs", "guard"} {
		_, err := loadMutated(t, func(m map[string]any) {
			paye := arr(obj(m, "taxes"), "types")[2].(map[string]any)
			delete(obj(paye, "frequencyGuard"), field)
		})
		if err == nil {
			t.Errorf("accepted missing %s", field)
		}
	}
}
