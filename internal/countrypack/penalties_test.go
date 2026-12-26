package countrypack

import (
	"strings"
	"testing"
)

func TestLoadNamesSupportedPenaltyFormulas(t *testing.T) {
	t.Parallel()
	_, err := loadMutated(t, func(m map[string]any) {
		obj(m, "accounting")["penalties"] = []any{map[string]any{
			"kind": "late_payment", "formula": "unknown", "capRatio": "1",
			"rates": []any{map[string]any{"id": "example", "from": m["validFrom"], "value": "0.1"}},
		}}
	})
	for _, want := range []string{"accounting.penalties", "fixed", "percent_of_tax", "percent_per_month_unpaid", "per_day_late"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("expected %q in load error, got %v", want, err)
		}
	}
}

func TestLoadRejectsInvalidPenalties(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(map[string]any, map[string]any){
		"blank kind":      func(p, _ map[string]any) { p["kind"] = " " },
		"negative relief": func(p, _ map[string]any) { p["waiveFirst"] = -1 },
		"both caps":       func(p, _ map[string]any) { p["capAmount"] = "10" },
		"missing cap":     func(p, _ map[string]any) { delete(p, "capRatio") },
		"negative cap":    func(p, _ map[string]any) { p["capRatio"] = "-1" },
		"gap":             func(_, r map[string]any) { r["from"] = "2026-01-02" },
		"missing rate":    func(_, r map[string]any) { delete(r, "value") },
		"negative rate":   func(_, r map[string]any) { r["value"] = "-0.1" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, func(m map[string]any) {
				policy := arr(obj(m, "accounting"), "penalties")[0].(map[string]any)
				change(policy, arr(policy, "rates")[0].(map[string]any))
			})
			if err == nil {
				t.Fatal("loaded invalid penalty policy")
			}
		})
	}
}

func TestPenaltyKindsAreRequiredAndUnique(t *testing.T) {
	t.Parallel()
	p, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	first := p.Accounting.Penalties[0]
	for _, policies := range [][]PenaltyPolicy{nil, {first, first}} {
		p.Accounting.Penalties = policies
		if err := p.checkPenalties(); err == nil {
			t.Errorf("accepted policies %+v", policies)
		}
	}
}
