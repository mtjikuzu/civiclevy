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
