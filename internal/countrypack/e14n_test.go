package countrypack

import "testing"

func TestE14nHighImpactTierPolicy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		tiers ProfileChangeTiers
		valid bool
	}{
		{"fallback", ProfileChangeTiers{}, true},
		{"reference", DefaultProfileChangeTiers(), true},
		{"branch bypass", ProfileChangeTiers{Tier1: []string{"/profile/branches"}, Tier2: []string{"/profile/directors"}}, false},
		{"director bypass", ProfileChangeTiers{Tier1: []string{"/profile/directors"}, Tier2: []string{"/profile/branches"}}, false},
		{"tax downgrade", ProfileChangeTiers{Tier2: []string{"/profile/branches", "/profile/directors", "/profile/tax_types"}}, false},
		{"ownership downgrade", ProfileChangeTiers{Tier2: []string{"/profile/branches", "/profile/directors", "/profile/ownership"}}, false},
	} {
		p, err := loadMutated(t, func(m map[string]any) { m["profileChangeTiers"] = tc.tiers })
		if (err == nil) != tc.valid {
			t.Fatalf("%s: load error %v", tc.name, err)
		}
		if tc.valid {
			assertProfileTiers(t, p, []string{"/profile/branches/0/name", "/profile/directors"}, ChangeTierMedium, 2)
			assertProfileTiers(t, p, []string{"/profile/ownership", "/profile/tax_types"}, ChangeTierHigh, 3)
		}
	}
}
