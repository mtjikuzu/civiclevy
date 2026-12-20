package countrypack

import "testing"

func TestE5ePhysicalArchiveConfiguration(t *testing.T) {
	t.Parallel()
	pack, err := Load(validPackBytes(t), testClock())
	if err != nil {
		t.Fatalf("Load reference pack = %v", err)
	}
	if pack.PhysicalArchiveEnabled() {
		t.Fatal("reference pack physical archive = enabled, want disabled")
	}
	absent, err := loadMutated(t, func(m map[string]any) {
		delete(m, "physicalArchive")
	})
	if err != nil {
		t.Fatalf("Load pack without physicalArchive = %v, want nil", err)
	}
	if absent.PhysicalArchiveEnabled() {
		t.Fatal("absent physical archive = enabled, want disabled")
	}
	enabled, err := loadMutated(t, func(m map[string]any) {
		set(m, "physicalArchive", map[string]any{
			"enabled": true,
			"format": map[string]any{"segments": []any{
				map[string]any{"kind": "letters", "length": 2},
				map[string]any{"kind": "digits", "length": 8},
			}},
		})
	})
	if err != nil {
		t.Fatalf("Load enabled physical archive = %v, want nil", err)
	}
	if !enabled.PhysicalArchiveEnabled() {
		t.Fatal("enabled physical archive = disabled, want enabled")
	}
	var nilPack *Pack
	if nilPack.PhysicalArchiveEnabled() {
		t.Fatal("nil pack physical archive = enabled, want disabled")
	}
	_, err = loadMutated(t, func(m map[string]any) {
		set(m, "physicalArchive", map[string]any{"enabled": true, "format": map[string]any{}})
	})
	assertNamedFailure(t, err, "physicalArchive.format", "")
	_, err = loadMutated(t, func(m map[string]any) {
		set(m, "physicalArchive", map[string]any{"enabled": true, "format": map[string]any{
			"segments": []any{map[string]any{"kind": "bogus", "length": 2}},
		}})
	})
	assertNamedFailure(t, err, "physicalArchive.format", "")
}
