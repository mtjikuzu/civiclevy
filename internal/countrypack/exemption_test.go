package countrypack

import (
	"testing"
)

func TestE10aAccreditationPolicyLookupAndChecks(t *testing.T) {
	t.Parallel()
	pack, err := Load(validPackBytes(t), testClock())
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	policy, found := pack.FindAccreditation("mission")
	if !found || !policy.ScopeAllowed("income_tax") || policy.ScopeAllowed("unknown") {
		t.Fatalf("mission policy = %+v found=%v", policy, found)
	}
	if !policy.TaxTypeExempt("income_tax") || policy.TaxTypeExempt("vat") {
		t.Fatalf("mission exempt tax types wrong: %+v", policy)
	}
	if _, found := pack.FindAccreditation("private_company"); found {
		t.Fatal("private_company must not carry an accreditation policy")
	}
	var nilPack *Pack
	if _, found := nilPack.FindAccreditation("mission"); found {
		t.Fatal("nil pack must not find accreditation policy")
	}
}

func TestE10aAccreditationValidationRejectsBadConfiguration(t *testing.T) {
	t.Parallel()
	cases := map[string][]AccreditationPolicy{
		"duplicate subtype": {
			{Subtype: "mission", ExemptionScopes: []string{"income_tax"}, ExemptTaxTypes: []string{"income_tax"}},
			{Subtype: "mission", ExemptionScopes: []string{"income_tax"}, ExemptTaxTypes: []string{"income_tax"}},
		},
		"missing subtype": {
			{ExemptionScopes: []string{"income_tax"}, ExemptTaxTypes: []string{"income_tax"}},
		},
		"missing scopes": {
			{Subtype: "mission", ExemptTaxTypes: []string{"income_tax"}},
		},
		"missing tax types": {
			{Subtype: "mission", ExemptionScopes: []string{"income_tax"}},
		},
	}
	for name, accreditations := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			base, err := Load(validPackBytes(t), testClock())
			if err != nil {
				t.Fatalf("load pack: %v", err)
			}
			copied := *base
			copied.Accreditations = accreditations
			if err := copied.checkAccreditations(); err == nil {
				t.Fatalf("%s: checkAccreditations accepted invalid configuration", name)
			}
		})
	}
}

func TestRefundPackRequiresPositiveCeilingsAndSigningPolicy(t *testing.T) {
	t.Parallel()
	for _, period := range []string{"quarterly", "annual"} {
		for _, value := range []string{"", "0.00", "-1.00", "bad"} {
			_, err := loadMutated(t, func(m map[string]any) {
				policy, ok := arr(m, "accreditations")[0].(map[string]any)
				if !ok {
					t.Fatal("missing diplomat policy")
				}
				obj(policy, "refundCeilings")[period] = value
			})
			if err == nil {
				t.Errorf("accepted ceiling %q", value)
			}
		}
	}
	for _, field := range []string{"refundTypes", "refundSerialPrefix"} {
		_, err := loadMutated(t, func(m map[string]any) { delete(obj(m, "credential"), field) })
		if err == nil {
			t.Errorf("accepted missing %s", field)
		}
	}
}
