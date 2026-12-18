package countrypack

import (
	"testing"
)

func TestProfileChangeTiersClassifyAndAggregate(t *testing.T) {
	t.Parallel()
	pack, err := Load(validPackBytes(t), testClock())
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	if got := pack.ChangeTierForField("/profile/contact/phone"); got != ChangeTierLow {
		t.Fatalf("phone tier = %d, want 1", got)
	}
	if got := pack.ChangeTierForField("/profile/addresses/0/locality"); got != ChangeTierMedium {
		t.Fatalf("address tier = %d, want 2", got)
	}
	if got := pack.ChangeTierForField("/profile/bank_reference"); got != ChangeTierHigh {
		t.Fatalf("bank tier = %d, want 3", got)
	}
	if got := pack.ChangeTierForField("/profile/not_classified"); got != ChangeTierHigh {
		t.Fatalf("unclassified tier = %d, want fail-safe 3", got)
	}
	tier, drivers, tiers := pack.EffectiveChangeTier([]string{
		"/profile/contact/phone", "/profile/bank_reference", "/profile/addresses/0/first_line",
	})
	if tier != ChangeTierHigh || len(drivers) != 1 || drivers[0] != "/profile/bank_reference" {
		t.Fatalf("effective tier/drivers = %d/%v", tier, drivers)
	}
	if tiers["/profile/contact/phone"] != ChangeTierLow ||
		tiers["/profile/addresses/0/first_line"] != ChangeTierMedium {
		t.Fatalf("field tier map = %v", tiers)
	}
	tier, drivers, _ = pack.EffectiveChangeTier(nil)
	if tier != ChangeTierNone || len(drivers) != 0 {
		t.Fatalf("empty effective tier/drivers = %d/%v", tier, drivers)
	}
}

func TestProfileChangeTiersFallbackAndCustomPack(t *testing.T) {
	t.Parallel()
	pack, err := Load(validPackBytes(t), testClock())
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	pack.ProfileChangeTiers = ProfileChangeTiers{}
	if got := pack.ChangeTierForField("/profile/contact/email"); got != ChangeTierLow {
		t.Fatalf("fallback email tier = %d, want 1", got)
	}
	pack.ProfileChangeTiers = ProfileChangeTiers{Tier1: []string{"/profile/bank_reference"}}
	if got := pack.ChangeTierForField("/profile/bank_reference"); got != ChangeTierLow {
		t.Fatalf("custom bank tier = %d, want 1", got)
	}
	if got := pack.ChangeTierForField("/profile/contact/phone"); got != ChangeTierHigh {
		t.Fatalf("custom unclassified tier = %d, want 3", got)
	}
}

func TestProfileChangeTiersValidation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		set  func(m map[string]any)
		want string
	}{
		{name: "invalid path", set: func(m map[string]any) {
			set(m, "profileChangeTiers", map[string]any{
				"tier1": []any{"contact/phone"}, "tier2": []any{}, "tier3": []any{},
			})
		}, want: "profileChangeTiers"},
		{name: "duplicate path", set: func(m map[string]any) {
			set(m, "profileChangeTiers", map[string]any{
				"tier1": []any{"/profile/contact/phone"},
				"tier2": []any{"/profile/contact/phone"},
				"tier3": []any{},
			})
		}, want: "profileChangeTiers"},
		{name: "whitespace path", set: func(m map[string]any) {
			set(m, "profileChangeTiers", map[string]any{
				"tier1": []any{"/profile/contact/phone "},
				"tier2": []any{}, "tier3": []any{},
			})
		}, want: "profileChangeTiers"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, tc.set)
			assertNamedFailure(t, err, tc.want, "")
		})
	}
	t.Run("empty table uses defaults", func(t *testing.T) {
		t.Parallel()
		pack, err := loadMutated(t, func(m map[string]any) {
			set(m, "profileChangeTiers", map[string]any{"tier1": []any{}, "tier2": []any{}, "tier3": []any{}})
		})
		if err != nil {
			t.Fatalf("load empty tier table: %v", err)
		}
		if got := pack.ChangeTierForField("/profile/contact/phone"); got != ChangeTierLow {
			t.Fatalf("empty table phone tier = %d, want 1", got)
		}
	})
}
