package countrypack

import (
	"strings"
	"testing"
)

func TestE3cPackConfiguresSuspensionExpiryPolicy(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("Default: %v", err)
	}
	if pack.Scheduling.SuspensionExpiryWarningDays != 30 {
		t.Fatalf("suspension expiry warning days = %d, want 30", pack.Scheduling.SuspensionExpiryWarningDays)
	}
	study, ok := pack.SuspensionReason("study_leave")
	if !ok || study.MaxMonths != 36 || !study.RequiresEvidence || study.Label != "Study leave" {
		t.Fatalf("study leave reason = %+v ok=%v, want 36 months and evidence", study, ok)
	}
	seasonal, ok := pack.SuspensionReason("seasonal_halt")
	if !ok || seasonal.MaxMonths != 6 || seasonal.RequiresEvidence {
		t.Fatalf("seasonal halt reason = %+v ok=%v, want 6 months without evidence", seasonal, ok)
	}
	if _, ok := pack.SuspensionReason("missing"); ok {
		t.Fatal("unknown suspension reason resolved")
	}
	var nilPack *Pack
	if _, ok := nilPack.SuspensionReason("study_leave"); ok {
		t.Fatal("nil pack resolved a suspension reason")
	}

	tests := []struct {
		name    string
		mutate  func(map[string]any)
		setting string
	}{
		{
			name: "zero warning days",
			mutate: func(m map[string]any) {
				set(obj(m, "scheduling"), "suspensionExpiryWarningDays", 0)
			},
			setting: "scheduling.suspensionExpiryWarningDays",
		},
		{
			name: "negative warning days",
			mutate: func(m map[string]any) {
				set(obj(m, "scheduling"), "suspensionExpiryWarningDays", -1)
			},
			setting: "scheduling.suspensionExpiryWarningDays",
		},
		{
			name: "invalid reason code",
			mutate: func(m map[string]any) {
				reasons := arr(obj(m, "suspension"), "reasons")
				reasons[0].(map[string]any)["code"] = "Study Leave"
			},
			setting: "suspension.reasons",
		},
		{
			name: "missing reason label",
			mutate: func(m map[string]any) {
				reasons := arr(obj(m, "suspension"), "reasons")
				reasons[0].(map[string]any)["label"] = ""
			},
			setting: "suspension.reasons",
		},
		{
			name: "nonpositive max months",
			mutate: func(m map[string]any) {
				reasons := arr(obj(m, "suspension"), "reasons")
				reasons[0].(map[string]any)["maxMonths"] = 0
			},
			setting: "suspension.reasons",
		},
		{
			name: "duplicate reason code",
			mutate: func(m map[string]any) {
				suspension := obj(m, "suspension")
				reasons := arr(suspension, "reasons")
				reasons = append(reasons, reasons[0])
				set(suspension, "reasons", reasons)
			},
			setting: "suspension.reasons",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, tt.mutate)
			if err == nil || !strings.Contains(err.Error(), tt.setting) {
				t.Fatalf("mutated pack error = %v, want setting %q", err, tt.setting)
			}
		})
	}
}
