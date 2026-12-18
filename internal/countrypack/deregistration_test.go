package countrypack

import "testing"

func TestE4cDeregistrationPolicyFromPack(t *testing.T) {
	t.Parallel()
	pack, err := Load(validPackBytes(t), testClock())
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	if got := pack.DeregistrationBalanceTolerance(); got != "0.00" {
		t.Fatalf("deregistration balance tolerance = %q, want 0.00", got)
	}
	if got := pack.DeregistrationRetentionYears(); got != DefaultDeregistrationRetentionYears {
		t.Fatalf("deregistration retention years = %d, want %d", got, DefaultDeregistrationRetentionYears)
	}
	if got := (&Pack{}).DeregistrationRetentionYears(); got != DefaultDeregistrationRetentionYears {
		t.Fatalf("empty pack retention years = %d, want %d", got, DefaultDeregistrationRetentionYears)
	}
	retained, err := loadMutated(t, func(m map[string]any) {
		set(m, "deregistration", map[string]any{"balanceTolerance": "0.00", "retentionYears": 7})
	})
	if err != nil {
		t.Fatalf("load custom retention pack: %v", err)
	}
	if got := retained.DeregistrationRetentionYears(); got != 7 {
		t.Fatalf("custom retention years = %d, want 7", got)
	}
	if _, err := loadMutated(t, func(m map[string]any) {
		set(m, "deregistration", map[string]any{"balanceTolerance": "0.00", "retentionYears": -1})
	}); err == nil {
		t.Fatal("negative retention years = nil error, want validation error")
	}
	if minor, err := pack.MoneyMinor("200.00"); err != nil || minor != 20000 {
		t.Fatalf("MoneyMinor(200.00) = %d/%v, want 20000", minor, err)
	}
	if _, err := pack.MoneyMinor("200.001"); err == nil {
		t.Fatal("MoneyMinor with excess precision = nil error, want error")
	}

	var missing *Pack
	if got := missing.DeregistrationBalanceTolerance(); got != "0" {
		t.Fatalf("nil pack tolerance = %q, want 0", got)
	}
	if minor, err := missing.MoneyMinor("0.01"); err != nil || minor != 1 {
		t.Fatalf("nil pack MoneyMinor(0.01) = %d/%v, want 1", minor, err)
	}

	custom, err := loadMutated(t, func(m map[string]any) {
		set(m, "deregistration", map[string]any{"balanceTolerance": "250.00"})
	})
	if err != nil {
		t.Fatalf("load custom tolerance pack: %v", err)
	}
	if got := custom.DeregistrationBalanceTolerance(); got != "250.00" {
		t.Fatalf("custom tolerance = %q, want 250.00", got)
	}

	if _, err := loadMutated(t, func(m map[string]any) {
		set(m, "deregistration", map[string]any{"balanceTolerance": "not-money"})
	}); err == nil {
		t.Fatal("invalid deregistration tolerance = nil error, want error")
	}
}
