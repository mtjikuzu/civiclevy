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
	assertProfileTier(t, pack, "/profile/contact/phone", ChangeTierLow, 1)
	assertProfileTier(t, pack, "/profile/addresses/0/locality", ChangeTierMedium, 2)
	assertProfileTier(t, pack, "/profile/bank_reference", ChangeTierHigh, 3)
	assertProfileTiers(t, pack, []string{
		"/profile/contact/postal_preference",
		"/profile/contact/correspondence_preference",
		"/profile/contact/postal",
		"/profile/contact/correspondence",
		"/profile/postal_preference",
		"/profile/correspondence_preference",
	}, ChangeTierLow, 1)
	assertProfileTiers(t, pack, []string{
		"/profile/given_names",
		"/profile/family_name",
		"/profile/registered_name",
		"/profile/financial_year_end",
	}, ChangeTierHigh, 3)
	assertProfileTier(t, pack, "/profile/not_classified", ChangeTierHigh, 3)
	assertEffectiveChangeTier(t, pack)
}

func assertProfileTiers(t *testing.T, pack *Pack, paths []string, wantTier, wantNumber int) {
	t.Helper()
	for _, path := range paths {
		assertProfileTier(t, pack, path, wantTier, wantNumber)
	}
}

func assertProfileTier(t *testing.T, pack *Pack, path string, wantTier, wantNumber int) {
	t.Helper()
	if got := pack.ChangeTierForField(path); got != wantTier {
		t.Fatalf("%s tier = %d, want %d", path, got, wantNumber)
	}
}

func assertEffectiveChangeTier(t *testing.T, pack *Pack) {
	t.Helper()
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
	if got := pack.ChangeTierForField("/profile/financial_year_end"); got != ChangeTierHigh {
		t.Fatalf("fallback year end tier = %d, want 3", got)
	}
	if got := pack.ChangeTierForField("/profile/given_names"); got != ChangeTierHigh {
		t.Fatalf("fallback legal name tier = %d, want 3", got)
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

func TestLegalReferralFields(t *testing.T) {
	t.Parallel()
	for _, fields := range [][]string{{"/profile/typo"}, {"/profile/addresses", "/profile/addresses"}} {
		_, err := loadMutated(t, func(m map[string]any) { set(m, "legalReferralFields", fields) })
		assertNamedFailure(t, err, "legalReferralFields", "")
	}
	p, err := loadMutated(t, func(m map[string]any) { set(m, "legalReferralFields", []string{"/profile/addresses"}) })
	if err != nil || !p.RequiresLegalReferral(map[string]int{"/profile/addresses/0": 2}) || p.RequiresLegalReferral(map[string]int{"/profile/addresses_extra": 2}) {
		t.Fatalf("legal referral fields: %v", err)
	}
}
