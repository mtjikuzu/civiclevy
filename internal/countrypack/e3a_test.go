package countrypack

import (
	"strings"
	"testing"
)

func TestE3aPackConfiguresSuspensionMonitorTimers(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("Default: %v", err)
	}
	if pack.Scheduling.SuspensionReminderDays != 7 || pack.Scheduling.SuspensionCancelDays != 15 {
		t.Fatalf("suspension timers = reminder %d cancel %d, want 7 and 15",
			pack.Scheduling.SuspensionReminderDays, pack.Scheduling.SuspensionCancelDays)
	}
	if _, err := loadMutated(t, func(m map[string]any) {
		set(obj(m, "scheduling"), "suspensionReminderDays", 0)
	}); err == nil || !strings.Contains(err.Error(), "scheduling.suspensionReminderDays") {
		t.Fatalf("zero suspension reminder error = %v, want scheduling.suspensionReminderDays", err)
	}
	if _, err := loadMutated(t, func(m map[string]any) {
		set(obj(m, "scheduling"), "suspensionCancelDays", 7)
	}); err == nil || !strings.Contains(err.Error(), "scheduling.suspensionCancelDays") {
		t.Fatalf("cancel before reminder error = %v, want scheduling.suspensionCancelDays", err)
	}
}
