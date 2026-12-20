package countrypack

import (
	"testing"
)

func TestE7bRelationshipKindsConfiguration(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	pack, err := Load(validPackBytes(t), testClock())
	if err != nil {
		t.Fatalf("Load reference pack = %v", err)
	}
	for _, kind := range []string{"head_office", "parent", "subsidiary", "vat_group"} {
		if !pack.HasRelationshipKind(kind) {
			t.Fatalf("reference pack relationship kind %q = false, want true", kind)
		}
	}
	if pack.HasRelationshipKind("supplier") {
		t.Fatal("reference pack relationship kind supplier = true, want false")
	}
	absent, err := loadMutated(t, func(m map[string]any) {
		delete(m, "relationshipKinds")
	})
	if err != nil {
		t.Fatalf("Load pack without relationshipKinds = %v, want nil", err)
	}
	if absent.HasRelationshipKind("parent") {
		t.Fatal("absent relationshipKinds accepted parent, want false")
	}
	custom, err := loadMutated(t, func(m map[string]any) {
		set(m, "relationshipKinds", []any{"franchise"})
	})
	if err != nil {
		t.Fatalf("Load pack with custom relationshipKinds = %v, want nil", err)
	}
	if !custom.HasRelationshipKind("franchise") || custom.HasRelationshipKind("parent") {
		t.Fatalf("custom relationshipKinds = %v, want only franchise", custom.RelationshipKinds)
	}
	var nilPack *Pack
	if nilPack.HasRelationshipKind("parent") {
		t.Fatal("nil pack accepted parent, want false")
	}
}

func TestE7bRelationshipTierClassification(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	pack, err := Load(validPackBytes(t), testClock())
	if err != nil {
		t.Fatalf("Load reference pack = %v", err)
	}
	if got := pack.ChangeTierForField("/profile/relationships"); got != ChangeTierHigh {
		t.Fatalf("reference pack tier for relationships = %d, want %d", got, ChangeTierHigh)
	}
	if got, paths, perField := pack.EffectiveChangeTier([]string{"/profile/relationships", "/profile/contact/phone"}); got != ChangeTierHigh || len(paths) == 0 || perField["/profile/relationships"] != ChangeTierHigh {
		t.Fatalf("effective tier = %d %v %v, want %d", got, paths, perField, ChangeTierHigh)
	}
	fallback, err := loadMutated(t, func(m map[string]any) {
		delete(m, "profileChangeTiers")
	})
	if err != nil {
		t.Fatalf("Load pack without profileChangeTiers = %v, want nil", err)
	}
	if got := fallback.ChangeTierForField("/profile/relationships"); got != ChangeTierHigh {
		t.Fatalf("fallback tier for relationships = %d, want %d", got, ChangeTierHigh)
	}
	if hasTierPath(DefaultProfileChangeTiers().Tier3, "/profile/relationships") == false {
		t.Fatal("DefaultProfileChangeTiers Tier3 missing /profile/relationships")
	}
}

func hasTierPath(paths []string, want string) bool {
	for _, path := range paths {
		if path == want {
			return true
		}
	}
	return false
}
