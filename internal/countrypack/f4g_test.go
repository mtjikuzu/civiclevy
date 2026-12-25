package countrypack

import "testing"

func TestF4gReferencePackSetsUploadLimit(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	if pack.Filing.Uploads.MaxBytes != 1<<20 {
		t.Fatalf("filing.uploads.maxBytes = %d, want 1048576", pack.Filing.Uploads.MaxBytes)
	}
}

func TestF4gPackValidatesUploadLimit(t *testing.T) {
	t.Parallel()
	valid, err := loadMutated(t, func(m map[string]any) {
		set(obj(m, "filing"), "uploads", map[string]any{"maxBytes": 2048})
	})
	if err != nil {
		t.Fatalf("load valid upload limit: %v", err)
	}
	if valid.Filing.Uploads.MaxBytes != 2048 {
		t.Fatalf("uploads.maxBytes = %d, want 2048", valid.Filing.Uploads.MaxBytes)
	}
	for _, tc := range []struct {
		name     string
		maxBytes any
	}{
		{"zero", 0},
		{"negative", -1},
		{"above bound", maxUploadBytes + 1},
		{"fractional", 10.5},
		{"missing", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, func(m map[string]any) {
				if tc.maxBytes == nil {
					delete(obj(m, "filing"), "uploads")
					return
				}
				set(obj(m, "filing"), "uploads", map[string]any{"maxBytes": tc.maxBytes})
			})
			assertNamedFailure(t, err, "filing.uploads.maxBytes", "")
		})
	}
}
