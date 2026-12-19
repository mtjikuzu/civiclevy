package countrypack

import (
	"testing"
)

func TestE2hEmergencyContactChangesPackOption(t *testing.T) {
	t.Parallel()
	pack, err := Load(validPackBytes(t), testClock())
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	if !pack.EmergencyContactChangesEnabled() {
		t.Fatal("reference pack emergency contact changes = disabled, want enabled")
	}

	absent, err := loadMutated(t, func(m map[string]any) {
		delete(m, "emergencyContactChanges")
	})
	if err != nil {
		t.Fatalf("load pack without emergencyContactChanges: %v", err)
	}
	if absent.EmergencyContactChangesEnabled() {
		t.Fatal("absent emergency contact changes option = enabled, want disabled")
	}

	disabled, err := loadMutated(t, func(m map[string]any) {
		set(m, "emergencyContactChanges", map[string]any{"enabled": false})
	})
	if err != nil {
		t.Fatalf("load pack with disabled emergencyContactChanges: %v", err)
	}
	if disabled.EmergencyContactChangesEnabled() {
		t.Fatal("disabled emergency contact changes option = enabled, want disabled")
	}

	var nilPack *Pack
	if nilPack.EmergencyContactChangesEnabled() {
		t.Fatal("nil pack emergency contact changes = enabled, want disabled")
	}
	if (&Pack{}).EmergencyContactChangesEnabled() {
		t.Fatal("defaulted pack emergency contact changes = enabled, want disabled")
	}
}
