package countrypack

import (
	"strings"
	"testing"
)

func TestReferenceHoldPolicy(t *testing.T) {
	t.Parallel()
	p, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]HoldPolicy{
		"dispute":       {StopsInterest: true, StopsPenalty: true, StopsCollection: true},
		"relief":        {StopsInterest: true, StopsPenalty: true, StopsCollection: true},
		"extension":     {StopsInterest: false, StopsPenalty: true, StopsCollection: true},
		"plan":          {StopsInterest: false, StopsPenalty: true, StopsCollection: true},
		"refund_verify": {},
	}
	for kind, expected := range want {
		got, ok := p.HoldPolicy(kind)
		if !ok || got != expected {
			t.Errorf("hold policy %s = %+v (%t), want %+v", kind, got, ok, expected)
		}
	}
	if _, ok := p.HoldPolicy("unknown"); ok {
		t.Fatal("unknown hold kind resolved")
	}
	if _, ok := (*Pack)(nil).HoldPolicy("dispute"); ok {
		t.Fatal("nil pack resolved a hold policy")
	}
}

func TestLoadRejectsInvalidHoldPolicies(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"incomplete stops", func(m map[string]any) {
			delete(obj(obj(obj(m, "accounting"), "holds"), "dispute"), "stopsInterest")
		}},
		{"invalid stop", func(m map[string]any) {
			obj(obj(obj(m, "accounting"), "holds"), "plan")["stopsInterest"] = "no"
		}},
		{"null stops", func(m map[string]any) {
			obj(obj(m, "accounting"), "holds")["plan"] = nil
		}},
		{"extra stop", func(m map[string]any) {
			obj(obj(obj(m, "accounting"), "holds"), "plan")["other"] = false
		}},
		{"missing section", func(m map[string]any) { delete(obj(m, "accounting"), "holds") }},
		{"empty section", func(m map[string]any) { obj(m, "accounting")["holds"] = map[string]any{} }},
		{"unknown kind", func(m map[string]any) {
			holds := obj(obj(m, "accounting"), "holds")
			holds["suspension"] = holds["plan"]
		}},
		{"missing kind", func(m map[string]any) { delete(obj(obj(m, "accounting"), "holds"), "relief") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, tc.mutate)
			if err == nil || !strings.Contains(err.Error(), "accounting.holds") {
				t.Fatalf("expected accounting.holds error, got %v", err)
			}
		})
	}
}
