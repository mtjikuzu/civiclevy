package party

import (
	"encoding/json"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const e12aToday = "2026-12-15"

func e12aPack(t *testing.T) *countrypack.Pack {
	t.Helper()
	pack, err := testpack.Default(clock.NewFixedClock(fixedInstant))
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	return pack
}

func e12aProfile(t *testing.T, pack *countrypack.Pack, base map[string]any) Profile {
	t.Helper()
	raw, err := json.Marshal(base)
	if err != nil {
		t.Fatalf("marshal profile: %v", err)
	}
	profile, issues := ParseProfile(raw, pack)
	if len(issues) != 0 {
		t.Fatalf("ParseProfile = %+v", issues)
	}
	return profile
}

func e12aHasIssue(issues []FieldIssue, pointer, reason string) bool {
	for _, issue := range issues {
		if issue.Pointer == pointer && issue.Reason == reason {
			return true
		}
	}
	return false
}

func TestE12aSubtypeValidationBranches(t *testing.T) {
	t.Parallel()
	pack := e12aPack(t)
	cases := []struct {
		name    string
		kind    string
		mutate  func(map[string]any)
		pointer string
		reason  string
	}{
		{
			name:    "unknown subtype",
			kind:    kindIndividual,
			mutate:  func(p map[string]any) { p["subtype"] = "unknown_subtype" },
			pointer: pointerSubtype,
			reason:  "unknown_code",
		},
		{
			name:    "blank subtype",
			kind:    kindIndividual,
			mutate:  func(p map[string]any) { p["subtype"] = "   " },
			pointer: pointerSubtype,
			reason:  "blank",
		},
		{
			name:    "subtype kind mismatch",
			kind:    kindIndividual,
			mutate:  func(p map[string]any) { p["subtype"] = "trust" },
			pointer: pointerSubtype,
			reason:  "not_allowed",
		},
		{
			name: "subtype residence mismatch",
			kind: kindIndividual,
			mutate: func(p map[string]any) {
				p["subtype"] = "non_resident_individual"
				p["residence_status"] = "resident"
				p["residence_country"] = "HOME"
			},
			pointer: pointerResidenceStatus,
			reason:  "invalid_residence",
		},
		{
			name: "organisation legal form mismatch",
			kind: kindOrganisation,
			mutate: func(p map[string]any) {
				p["subtype"] = "trust"
				p["legal_form"] = "company"
			},
			pointer: pointerLegalForm,
			reason:  "not_allowed",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base := validIndividual()
			if tc.kind == kindOrganisation {
				base = validOrganisation()
			}
			tc.mutate(base)
			profile := e12aProfile(t, pack, base)
			issues := ValidateProfile(tc.kind, "full", &profile, pack, e12aToday)
			if !e12aHasIssue(issues, tc.pointer, tc.reason) {
				t.Fatalf("issues = %+v, want %s %s", issues, tc.pointer, tc.reason)
			}
		})
	}
}

func TestE12aSubtypeValidationAcceptsAndFillsLegalForm(t *testing.T) {
	t.Parallel()
	pack := e12aPack(t)

	individual := validIndividual()
	individual["subtype"] = "resident_individual"
	indProfile := e12aProfile(t, pack, individual)
	if issues := ValidateProfile(kindIndividual, "full", &indProfile, pack, e12aToday); len(issues) != 0 {
		t.Fatalf("valid individual subtype issues = %+v", issues)
	}

	organisation := validOrganisation()
	delete(organisation, "legal_form")
	organisation["subtype"] = "trust"
	orgProfile := e12aProfile(t, pack, organisation)
	if issues := ValidateProfile(kindOrganisation, "full", &orgProfile, pack, e12aToday); len(issues) != 0 {
		t.Fatalf("valid trust subtype issues = %+v", issues)
	}
	if orgProfile.LegalForm == nil || *orgProfile.LegalForm != "trust" {
		t.Fatalf("derived legal form = %v, want trust", orgProfile.LegalForm)
	}

	matching := validOrganisation()
	matching["subtype"] = "trust"
	matching["legal_form"] = "trust"
	matchProfile := e12aProfile(t, pack, matching)
	if issues := ValidateProfile(kindOrganisation, "full", &matchProfile, pack, e12aToday); len(issues) != 0 {
		t.Fatalf("matching legal form issues = %+v", issues)
	}
}

func TestE12aLegalFormUnsupportedInIncorporationCountry(t *testing.T) {
	t.Parallel()
	base := e12aPack(t)
	pack := *base
	forms := make([]countrypack.LegalForm, len(base.LegalForms))
	copy(forms, base.LegalForms)
	for i := range forms {
		if forms[i].Code == "company" {
			forms[i].Issuers = []string{"HOME"}
		}
	}
	pack.LegalForms = forms
	organisation := validOrganisation()
	organisation["incorporation_country"] = "AWAY"
	profile := e12aProfile(t, &pack, organisation)
	issues := ValidateProfile(kindOrganisation, "full", &profile, &pack, e12aToday)
	if !e12aHasIssue(issues, pointerLegalForm, "unsupported") {
		t.Fatalf("issues = %+v, want legal form unsupported", issues)
	}
}

func TestE12aCompletenessUsesSubtypeRequirements(t *testing.T) {
	t.Parallel()
	pack := e12aPack(t)

	trust := validOrganisation()
	trust["subtype"] = "trust"
	trust["legal_form"] = "trust"
	delete(trust, "company_number")
	delete(trust, "financial_year_end")
	profile := e12aProfile(t, pack, trust)
	missing, _ := CheckCompleteness(kindOrganisation, "full", profile, pack, e12aToday)
	for _, pointer := range []string{"/profile/trustee", "/profile/beneficiary"} {
		if !e12aHasIssue(missing, pointer, "missing") {
			t.Fatalf("trust missing = %+v, want %s", missing, pointer)
		}
	}
	if e12aHasIssue(missing, "/profile/company_number", "missing") {
		t.Fatalf("trust requested company number: %+v", missing)
	}
	if e12aHasIssue(missing, "/profile/financial_year_end", "missing") {
		t.Fatalf("trust requested financial year end: %+v", missing)
	}

	company := validOrganisation()
	company["subtype"] = "private_company"
	company["legal_form"] = "private_company"
	delete(company, "company_number")
	delete(company, "financial_year_end")
	companyProfile := e12aProfile(t, pack, company)
	companyMissing, _ := CheckCompleteness(kindOrganisation, "full", companyProfile, pack, e12aToday)
	for _, pointer := range []string{"/profile/company_number", "/profile/financial_year_end"} {
		if !e12aHasIssue(companyMissing, pointer, "missing") {
			t.Fatalf("company missing = %+v, want %s", companyMissing, pointer)
		}
	}
	if e12aHasIssue(companyMissing, "/profile/trustee", "missing") {
		t.Fatalf("company requested trustee: %+v", companyMissing)
	}
}

func TestE12aCompletenessIgnoresUnknownOrWrongKindSubtype(t *testing.T) {
	t.Parallel()
	pack := e12aPack(t)

	for _, subtype := range []string{"unknown_subtype", "trust"} {
		t.Run(subtype, func(t *testing.T) {
			t.Parallel()
			profileMap := validIndividual()
			profileMap["subtype"] = subtype
			delete(profileMap, "given_names")
			profile := e12aProfile(t, pack, profileMap)
			missing, invalid := CheckCompleteness(kindIndividual, "full", profile, pack, e12aToday)
			if !e12aHasIssue(missing, "/profile/given_names", "missing") {
				t.Fatalf("fallback completeness missing = %+v, want given names", missing)
			}
			if subtype == "unknown_subtype" && !e12aHasIssue(invalid, pointerSubtype, "unknown_code") {
				t.Fatalf("invalid = %+v, want unknown subtype", invalid)
			}
			if subtype == "trust" && !e12aHasIssue(invalid, pointerSubtype, "not_allowed") {
				t.Fatalf("invalid = %+v, want kind mismatch", invalid)
			}
		})
	}

	noSubtype := validIndividual()
	delete(noSubtype, "family_name")
	profile := e12aProfile(t, pack, noSubtype)
	missing, _ := CheckCompleteness(kindIndividual, "full", profile, pack, e12aToday)
	if !e12aHasIssue(missing, "/profile/family_name", "missing") {
		t.Fatalf("no subtype completeness missing = %+v, want family name", missing)
	}
}
