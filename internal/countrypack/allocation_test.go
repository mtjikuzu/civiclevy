package countrypack

import (
	"slices"
	"strings"
	"testing"
)

func TestReferenceAllocationPolicy(t *testing.T) {
	t.Parallel()
	p, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	got := p.Accounting.Allocation
	tiers := []string{"due_date", "liability_type", "tax_type", "period"}
	components := []string{interestComponent, "RPPIN", "LPPEN", "LFPEN", "LRPEN", "FEE", "TAXLB", "RPPISTL", "SUSPS"}
	if !slices.Equal(got.Tiers, tiers) || !slices.Equal(got.ComponentOrder, components) {
		t.Errorf("unexpected allocation order: %+v", got)
	}
	if !got.Earmarking || got.Sweep.CrossTax || !got.Sweep.ExcludeGenerated {
		t.Errorf("unexpected allocation switches: %+v", got)
	}
}

func TestLoadAllocationHonoursPackOverrides(t *testing.T) {
	t.Parallel()
	p, err := loadMutated(t, func(m map[string]any) {
		a := obj(obj(m, "accounting"), "allocation")
		a["tiers"] = []string{"period", "due_date"}
		slices.Reverse(arr(a, "componentOrder"))
		a["earmarking"] = false
		a["sweep"] = map[string]any{"crossTax": true, "excludeGenerated": false}
	})
	if err != nil {
		t.Fatal(err)
	}
	got := p.Accounting.Allocation
	if !slices.Equal(got.Tiers, []string{"period", "due_date"}) || got.ComponentOrder[0] != "SUSPS" ||
		got.Earmarking || !got.Sweep.CrossTax || got.Sweep.ExcludeGenerated {
		t.Errorf("allocation overrides lost: %+v", got)
	}
}

func TestLoadUnknownAllocationTierListsAllowedNames(t *testing.T) {
	t.Parallel()
	_, err := loadMutated(t, func(m map[string]any) {
		obj(obj(m, "accounting"), "allocation")["tiers"] = []string{"oldest"}
	})
	for _, want := range []string{"accounting.allocation.tiers", "due_date", "liability_type", "tax_type", "period"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("want %q in error, got %v", want, err)
		}
	}
}

func TestLoadRejectsInvalidAllocation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(map[string]any)
		want   string
	}{
		{"missing policy", func(m map[string]any) { delete(m, "allocation") }, "tiers"},
		{"repeated tier", func(m map[string]any) {
			obj(m, "allocation")["tiers"] = []string{"period", "tax_type", "period"}
		}, "repeated tier"},
		{"repeated component", func(m map[string]any) {
			a := obj(m, "allocation")
			a["componentOrder"] = append(arr(a, "componentOrder"), interestComponent)
		}, "duplicate"},
		{"unknown component", func(m map[string]any) {
			a := obj(m, "allocation")
			a["componentOrder"] = append(arr(a, "componentOrder"), "UNKNOWN")
		}, "unknown component"},
		{"unranked chart component", func(m map[string]any) {
			arr(m, "chart")[0].(map[string]any)["component"] = "PROPA"
		}, "PROPA"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, func(m map[string]any) { tc.change(obj(m, "accounting")) })
			if err == nil || !strings.Contains(err.Error(), "accounting.allocation") || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected allocation error containing %q, got %v", tc.want, err)
			}
		})
	}
}
