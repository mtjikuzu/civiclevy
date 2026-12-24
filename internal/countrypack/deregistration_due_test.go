package countrypack

import "testing"

func TestDeregistrationDueIntervalDefaultsAndValidation(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("Default pack: %v", err)
	}
	if got := pack.DeregistrationDueInterval(); got != DefaultFinalReturnDueDays {
		t.Fatalf("default deregistration due interval = %d, want %d", got, DefaultFinalReturnDueDays)
	}
	if got := (&Pack{}).DeregistrationDueInterval(); got != DefaultFinalReturnDueDays {
		t.Fatalf("empty pack deregistration due interval = %d, want %d", got, DefaultFinalReturnDueDays)
	}
	configured, err := loadMutated(t, func(m map[string]any) {
		vat := obj(obj(m, "taxes"), "vat")
		vat["finalReturnDueDays"] = 14
		set(obj(m, "filing"), "finalReturn", map[string]any{"dueIntervalDays": 14})
	})
	if err != nil {
		t.Fatalf("load configured due interval: %v", err)
	}
	if got := configured.DeregistrationDueInterval(); got != 14 {
		t.Fatalf("configured deregistration due interval = %d, want 14", got)
	}
	if _, err := loadMutated(t, func(m map[string]any) {
		vat := obj(obj(m, "taxes"), "vat")
		vat["finalReturnDueDays"] = 366
	}); err == nil {
		t.Fatal("out-of-range finalReturnDueDays = nil error, want validation error")
	}
}
