package countrypack

import "testing"

func TestF4dReferencePackSetsBulkItemLimit(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	if pack.Filing.Bulk.MaxItems != 50 {
		t.Fatalf("filing.bulk.maxItems = %d, want 50", pack.Filing.Bulk.MaxItems)
	}
}

func TestF4dPackValidatesBulkItemLimit(t *testing.T) {
	t.Parallel()
	valid, err := loadMutated(t, func(m map[string]any) {
		set(obj(m, "filing"), "bulk", map[string]any{"maxItems": 25})
	})
	if err != nil {
		t.Fatalf("load valid bulk limit: %v", err)
	}
	if valid.Filing.Bulk.MaxItems != 25 {
		t.Fatalf("bulk.maxItems = %d, want 25", valid.Filing.Bulk.MaxItems)
	}
	for _, tc := range []struct {
		name     string
		maxItems any
	}{
		{"zero", 0},
		{"negative", -1},
		{"above bound", maxBulkItems + 1},
		{"fractional", 10.5},
		{"missing", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, func(m map[string]any) {
				if tc.maxItems == nil {
					delete(obj(m, "filing"), "bulk")
					return
				}
				set(obj(m, "filing"), "bulk", map[string]any{"maxItems": tc.maxItems})
			})
			assertNamedFailure(t, err, "filing.bulk.maxItems", "")
		})
	}
}
