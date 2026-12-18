package countrypack

import (
	"strings"
	"testing"
)

func TestE1cPackConfiguresTaskNoticeSLA(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("Default: %v", err)
	}
	if pack.Scheduling.TaskNoticeSLADays != 2 {
		t.Fatalf("taskNoticeSlaDays = %d, want 2", pack.Scheduling.TaskNoticeSLADays)
	}
	if _, err := loadMutated(t, func(m map[string]any) {
		set(obj(m, "scheduling"), "taskNoticeSlaDays", 0)
	}); err == nil || !strings.Contains(err.Error(), "scheduling.taskNoticeSlaDays") {
		t.Fatalf("zero task notice SLA error = %v, want scheduling.taskNoticeSlaDays", err)
	}
}
