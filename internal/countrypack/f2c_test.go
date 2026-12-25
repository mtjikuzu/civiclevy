package countrypack

import (
	"strings"
	"testing"
)

func TestF2cReferencePackDeclaresFilingReminders(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("Default: %v", err)
	}
	want := []int{-7, -1, 1, 30, 60}
	if len(pack.Filing.Reminders.Offsets) != len(want) {
		t.Fatalf("filing reminder offsets = %v, want %v", pack.Filing.Reminders.Offsets, want)
	}
	for i, offset := range want {
		if pack.Filing.Reminders.Offsets[i] != offset {
			t.Fatalf("filing reminder offsets = %v, want %v", pack.Filing.Reminders.Offsets, want)
		}
	}
	family, ok := pack.Notices["filing_reminder"]
	if !ok || len(family.Active("en", "2026-06-15")) == 0 {
		t.Fatalf("filing_reminder family = %+v, want an active email template", family)
	}
}

func TestF2cFilingReminderOffsetsAndNoticeFailClosed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		mutate func(map[string]any)
		want   string
	}{
		{"missing reminders", func(m map[string]any) {
			delete(obj(m, "filing"), "reminders")
		}, "filing.reminders.offsets"},
		{"empty offsets", func(m map[string]any) {
			obj(obj(m, "filing"), "reminders")["offsets"] = []any{}
		}, "filing.reminders.offsets"},
		{"duplicate offset", func(m map[string]any) {
			obj(obj(m, "filing"), "reminders")["offsets"] = []any{-7, 1, -7}
		}, "filing.reminders.offsets"},
		{"out of range offset", func(m map[string]any) {
			obj(obj(m, "filing"), "reminders")["offsets"] = []any{0, 367}
		}, "filing.reminders.offsets"},
		{"missing reminder notice family", func(m map[string]any) {
			delete(obj(m, "notices"), "filing_reminder")
		}, "filing_reminder"},
		{"reminder notice has no template in force", func(m map[string]any) {
			family := obj(obj(m, "notices"), "filing_reminder")
			for _, raw := range arr(family, "templates") {
				raw.(map[string]any)["effectiveFrom"] = "2036-01-01"
			}
		}, "filing_reminder"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, tc.mutate)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("load error = %v, want error naming %s", err, tc.want)
			}
		})
	}
}
