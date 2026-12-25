package countrypack

import (
	"strings"
	"testing"
)

func TestF6aReferencePackEscalationDays(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("Default: %v", err)
	}
	if got := pack.EscalationDays("vat", SizeSmall); got != 90 {
		t.Fatalf("small segment escalation days = %d, want 90", got)
	}
	if got := pack.EscalationDays("vat", SizeLarge); got != 30 {
		t.Fatalf("large segment escalation days = %d, want 30", got)
	}
	if got := pack.EscalationDays("paye", "unknown"); got != 90 {
		t.Fatalf("default escalation days = %d, want 90", got)
	}
	var nilPack *Pack
	if got := nilPack.EscalationDays("vat", SizeSmall); got != 0 {
		t.Fatalf("nil pack escalation days = %d, want 0", got)
	}
}

func TestF6aEscalationDayResolvesTaxTypeAndSegmentOverrides(t *testing.T) {
	t.Parallel()
	pack, err := loadMutated(t, func(m map[string]any) {
		set(obj(obj(obj(m, "filing"), "nonFilers"), "escalationDays"), "byTaxType", map[string]any{
			"vat":  60,
			"paye": 45,
		})
	})
	if err != nil {
		t.Fatalf("Load with escalation overrides: %v", err)
	}
	for _, tc := range []struct {
		taxType, segment string
		want             int
	}{
		{"vat", SizeSmall, 60},
		{"vat", SizeLarge, 30},
		{"paye", SizeSmall, 45},
		{"income_tax", SizeMedium, 90},
	} {
		if got := pack.EscalationDays(tc.taxType, tc.segment); got != tc.want {
			t.Fatalf("EscalationDays(%q, %q) = %d, want %d", tc.taxType, tc.segment, got, tc.want)
		}
	}
}

func TestF6aPackRejectsInvalidNonFilerEscalation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		setting string
		mutate  func(map[string]any)
	}{
		{name: "missing nonFilers", setting: "filing.nonFilers.escalationDays.default",
			mutate: func(m map[string]any) { delete(obj(m, "filing"), "nonFilers") }},
		{name: "zero default", setting: "filing.nonFilers.escalationDays.default",
			mutate: func(m map[string]any) {
				set(obj(obj(obj(m, "filing"), "nonFilers"), "escalationDays"), "default", 0)
			}},
		{name: "negative default", setting: "filing.nonFilers.escalationDays.default",
			mutate: func(m map[string]any) {
				set(obj(obj(obj(m, "filing"), "nonFilers"), "escalationDays"), "default", -1)
			}},
		{name: "default above cap", setting: "filing.nonFilers.escalationDays.default",
			mutate: func(m map[string]any) {
				set(obj(obj(obj(m, "filing"), "nonFilers"), "escalationDays"), "default", maxEscalationDays+1)
			}},
		{name: "unknown tax type", setting: "filing.nonFilers.escalationDays.byTaxType",
			mutate: func(m map[string]any) {
				set(obj(obj(obj(m, "filing"), "nonFilers"), "escalationDays"), "byTaxType", map[string]any{"unknown": 10})
			}},
		{name: "zero tax type days", setting: "filing.nonFilers.escalationDays.byTaxType.vat",
			mutate: func(m map[string]any) {
				set(obj(obj(obj(m, "filing"), "nonFilers"), "escalationDays"), "byTaxType", map[string]any{"vat": 0})
			}},
		{name: "unknown segment", setting: "filing.nonFilers.escalationDays.bySegment",
			mutate: func(m map[string]any) {
				set(obj(obj(obj(m, "filing"), "nonFilers"), "escalationDays"), "bySegment", map[string]any{"unknown": 10})
			}},
		{name: "zero segment days", setting: "filing.nonFilers.escalationDays.bySegment.large",
			mutate: func(m map[string]any) {
				set(obj(obj(obj(m, "filing"), "nonFilers"), "escalationDays"), "bySegment", map[string]any{SizeLarge: 0})
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, tc.mutate)
			if err == nil || !strings.Contains(err.Error(), tc.setting) {
				t.Fatalf("Load error = %v, want validation error naming %s", err, tc.setting)
			}
		})
	}
}
