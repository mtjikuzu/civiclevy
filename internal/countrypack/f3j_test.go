package countrypack

import "testing"

func TestF3jReferencePackDeclaresDormantPolicy(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	if pack.Filing.DormantPolicy != FilingDormantWaive ||
		!pack.WaivesDormantDuties() || pack.KeepsDormantDuties() {
		t.Fatalf("dormant policy = %q, want waive", pack.Filing.DormantPolicy)
	}
}

func TestF3jDormantPolicyAcceptsKeepAndRefusesUnknown(t *testing.T) {
	t.Parallel()
	kept, err := loadMutated(t, func(m map[string]any) {
		set(obj(m, "filing"), "dormantPolicy", FilingDormantKeep)
	})
	if err != nil {
		t.Fatalf("load keep policy: %v", err)
	}
	if !kept.KeepsDormantDuties() || kept.WaivesDormantDuties() {
		t.Fatalf("keep policy = %q", kept.Filing.DormantPolicy)
	}
	if _, err := loadMutated(t, func(m map[string]any) {
		delete(obj(m, "filing"), "dormantPolicy")
	}); err != nil {
		t.Fatalf("missing policy should default to keep: %v", err)
	}
	_, err = loadMutated(t, func(m map[string]any) {
		set(obj(m, "filing"), "dormantPolicy", "ignore")
	})
	assertNamedFailure(t, err, "filing.dormantPolicy", "")
}
