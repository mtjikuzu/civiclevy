package countrypack

import (
	"strings"
	"testing"
)

func TestReferencePlansPolicy(t *testing.T) {
	t.Parallel()
	p, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	plans := p.Accounting.Plans
	if plans.Allocation != PlanAllocationOldestInstalmentFirst ||
		plans.EffectiveAllocation() != PlanAllocationOldestInstalmentFirst {
		t.Fatalf("unexpected plans policy: %+v", plans)
	}
}

func TestPlansPolicyDefaultsToOldestInstalmentFirst(t *testing.T) {
	t.Parallel()
	p, err := loadMutated(t, func(m map[string]any) {
		delete(obj(m, "accounting"), "plans")
	})
	if err != nil {
		t.Fatalf("load pack without plans settings: %v", err)
	}
	plans := p.Accounting.Plans
	if plans.Allocation != "" || plans.EffectiveAllocation() != PlanAllocationOldestInstalmentFirst {
		t.Fatalf("default plans policy = %+v", plans)
	}
}

func TestLoadAcceptsPrincipalFirstPlanAllocation(t *testing.T) {
	t.Parallel()
	p, err := loadMutated(t, func(m map[string]any) {
		obj(obj(m, "accounting"), "plans")["allocation"] = PlanAllocationPrincipalFirst
	})
	if err != nil {
		t.Fatal(err)
	}
	if p.Accounting.Plans.EffectiveAllocation() != PlanAllocationPrincipalFirst {
		t.Fatalf("plans policy = %+v", p.Accounting.Plans)
	}
}

func TestLoadRejectsUnknownPlanAllocation(t *testing.T) {
	t.Parallel()
	_, err := loadMutated(t, func(m map[string]any) {
		obj(obj(m, "accounting"), "plans")["allocation"] = "newest_first"
	})
	if err == nil || !strings.Contains(err.Error(), PlanAllocationSetting) {
		t.Fatalf("want error naming %s, got %v", PlanAllocationSetting, err)
	}
}
