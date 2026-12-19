package countrypack

import (
	"strings"
	"testing"
)

func TestE12cNameComparisonThresholdsFromPack(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	pack, err := Load(validPackBytes(t), testClock())
	if err != nil {
		t.Fatalf("Load default pack = %v", err)
	}
	if pack.NameComparison.MinLengthForEdit != 5 ||
		pack.NameComparison.AdvisoryThreshold != 80 || pack.NameComparison.BlockThreshold != 95 {
		t.Fatalf("configured name comparison = %+v, want min 5 advisory 80 block 95", pack.NameComparison)
	}
	custom, err := loadMutated(t, func(m map[string]any) {
		set(m, "nameComparison", map[string]any{
			"minLengthForEdit": 6, "advisoryThreshold": 70, "blockThreshold": 90,
		})
	})
	if err != nil {
		t.Fatalf("Load custom thresholds = %v", err)
	}
	if custom.NameComparison.MinLengthForEdit != 6 ||
		custom.NameComparison.AdvisoryThreshold != 70 || custom.NameComparison.BlockThreshold != 90 {
		t.Fatalf("custom name comparison = %+v", custom.NameComparison)
	}
}

func TestE12cNameComparisonValidationRejectsInvalidThresholds(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	cases := []struct {
		name    string
		setting string
		value   map[string]any
	}{
		{name: "zero min length", setting: "nameComparison.minLengthForEdit", value: map[string]any{"minLengthForEdit": 0, "advisoryThreshold": 80, "blockThreshold": 95}},
		{name: "zero advisory", setting: "nameComparison.advisoryThreshold", value: map[string]any{"minLengthForEdit": 5, "advisoryThreshold": 0, "blockThreshold": 95}},
		{name: "advisory above hundred", setting: "nameComparison.advisoryThreshold", value: map[string]any{"minLengthForEdit": 5, "advisoryThreshold": 101, "blockThreshold": 105}},
		{name: "zero block", setting: "nameComparison.blockThreshold", value: map[string]any{"minLengthForEdit": 5, "advisoryThreshold": 80, "blockThreshold": 0}},
		{name: "block above hundred", setting: "nameComparison.blockThreshold", value: map[string]any{"minLengthForEdit": 5, "advisoryThreshold": 80, "blockThreshold": 101}},
		{name: "equal thresholds", setting: "nameComparison", value: map[string]any{"minLengthForEdit": 5, "advisoryThreshold": 90, "blockThreshold": 90}},
		{name: "reversed thresholds", setting: "nameComparison", value: map[string]any{"minLengthForEdit": 5, "advisoryThreshold": 96, "blockThreshold": 95}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_ = t.Context()
			_, err := loadMutated(t, func(m map[string]any) { set(m, "nameComparison", tc.value) })
			if err == nil {
				t.Fatalf("load = nil, want error naming %q", tc.setting)
			}
			if !strings.Contains(err.Error(), tc.setting) {
				t.Fatalf("error %q does not name setting %q", err, tc.setting)
			}
		})
	}
}
