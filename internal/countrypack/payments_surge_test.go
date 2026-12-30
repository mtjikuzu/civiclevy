package countrypack

import "testing"

func TestReferencePackSetsSurgeWatchBaseline(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	if pack.Payments.SurgeWatch.BaselineClaims != 100 || pack.SurgeBaselineClaims() != 100 {
		t.Fatalf("payments.surgeWatch.baselineClaims = %d, want 100", pack.SurgeBaselineClaims())
	}
	var missing *Pack
	if missing.SurgeBaselineClaims() != 0 {
		t.Fatal("nil pack reported a surge baseline")
	}
}

func TestSurgeWatchRejectsNegativeBaseline(t *testing.T) {
	t.Parallel()
	_, err := loadMutated(t, func(m map[string]any) {
		obj(obj(m, "payments"), "surgeWatch")["baselineClaims"] = -1
	})
	assertNamedFailure(t, err, "payments.surgeWatch.baselineClaims", "")
}

func TestSurgeWatchDefaultsOffWithoutSetting(t *testing.T) {
	t.Parallel()
	_, err := loadMutated(t, func(m map[string]any) {
		delete(obj(m, "payments"), "surgeWatch")
	})
	if err != nil {
		t.Fatalf("absent surgeWatch = %v", err)
	}
}
