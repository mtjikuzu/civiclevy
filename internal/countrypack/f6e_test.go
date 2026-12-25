package countrypack

import (
	"testing"
)

func TestF6eReferencePackRolesAndDeemedEligibility(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("Default: %v", err)
	}
	roles := make(map[string]bool, len(pack.Roles))
	for _, role := range pack.Roles {
		roles[role.Code] = true
	}
	for _, role := range []string{"enforcement_officer", "enforcement_manager"} {
		if !roles[role] {
			t.Fatalf("reference pack roles %v missing %s", roles, role)
		}
	}
	for _, tc := range []struct {
		returnType string
		want       bool
	}{
		{"vat_monthly", true},
		{"vat_quarterly", true},
		{"income_annual", true},
		{"paye_monthly", false},
		{"unknown", false},
	} {
		if got := pack.DeemedEligible(tc.returnType); got != tc.want {
			t.Fatalf("DeemedEligible(%q) = %v, want %v", tc.returnType, got, tc.want)
		}
	}
	var nilPack *Pack
	if nilPack.DeemedEligible("vat_monthly") {
		t.Fatal("nil pack made vat_monthly deemed eligible")
	}
	review, err := pack.FilingApproval("deemed_assessment")
	if err != nil {
		t.Fatalf("FilingApproval(deemed_assessment): %v", err)
	}
	if len(review.Schedule.Chain) != 1 || review.Schedule.Chain[0].Role != "enforcement_manager" ||
		review.Schedule.Chain[0].Minimum != 1 {
		t.Fatalf("deemed approval chain = %+v, want one enforcement_manager", review.Schedule.Chain)
	}
}

func TestF6eDeemedEligibilityFollowsPackFlag(t *testing.T) {
	t.Parallel()
	pack, err := loadMutated(t, func(m map[string]any) {
		set(filingReturnType(m, "vat_monthly"), "deemedEligible", false)
		set(filingReturnType(m, "paye_monthly"), "deemedEligible", true)
	})
	if err != nil {
		t.Fatalf("load mutated pack: %v", err)
	}
	if pack.DeemedEligible("vat_monthly") {
		t.Fatal("pack flag false still made vat_monthly deemed eligible")
	}
	if !pack.DeemedEligible("paye_monthly") {
		t.Fatal("pack flag true did not make paye_monthly deemed eligible")
	}
}
