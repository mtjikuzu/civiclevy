package party

import "testing"

func TestE13jRejectInvalidDigitalDetails(t *testing.T) {
	t.Parallel()
	pack := e12aPack(t)
	base := validOrganisation()
	base[PurposeDigitalVAT] = map[string]any{
		"role": "retailer", "service": "goods", "home_tin": "???", "settlement_country": "HOME",
		"settlement_bank_reference": "bad", "fiscal_representative_reference": "!",
	}
	p := e12aProfile(t, pack, base)
	issues := ValidateProfile(kindOrganisation, PurposeDigitalVAT, &p, pack, e12aToday)
	for _, pointer := range []string{rolePath, servicePath, tinPath, settlementCountryPath, settlementBankPath, fiscalRepPath, pointerResidenceStatus} {
		found := false
		for _, issue := range issues {
			if issue.Pointer == pointer {
				found = true
			}
		}
		if !found {
			t.Errorf("expected rejection at %s: %+v", pointer, issues)
		}
	}
	if !e12aHasIssue(ValidateProfile(kindOrganisation, purposeFull, &p, pack, e12aToday), digitalPath, "not_allowed") {
		t.Fatal("digital details on ordinary application")
	}
	if !e12aHasIssue(ValidateProfile(kindIndividual, PurposeDigitalVAT, &Profile{}, pack, e12aToday), "/kind", "not_allowed") {
		t.Fatal("individual on digital track")
	}
}

func TestE13jAllDomesticOverridesSatisfied(t *testing.T) {
	t.Parallel()
	pack := e12aPack(t)
	pack.DigitalVATDomesticRequirements = []string{"address", "bank", "fiscal_representative"}
	base := validOrganisation()
	base["residence_status"] = "non_resident"
	base["residence_country"] = "AWAY"
	base["bank_reference"] = "BANK00000001"
	base[PurposeDigitalVAT] = map[string]any{"role": "supplier", "service": "remote", "home_tin": "TIN-1234", "settlement_country": "AWAY", "settlement_bank_reference": "BANK00000002", "fiscal_representative_reference": "PROOF12345"}
	p := e12aProfile(t, pack, base)
	missing, invalid := CheckCompleteness(kindOrganisation, PurposeDigitalVAT, p, pack, e12aToday)
	if len(missing)+len(invalid) != 0 {
		t.Fatalf("missing %+v, invalid %+v", missing, invalid)
	}
}
