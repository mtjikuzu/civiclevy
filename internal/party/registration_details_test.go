package party

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func TestE15fCategoryRequirements(t *testing.T) {
	t.Parallel()
	p := e12aPack(t)
	company := Profile{LegalForm: stringPtrForTest("company")}
	partnership := Profile{LegalForm: stringPtrForTest("partnership")}
	person := Profile{GivenNames: stringPtrForTest("Ann")}
	type details = countrypack.RegistrationDetails
	two := 2
	for _, tc := range []struct {
		profile     Profile
		declaration *details
		field       string
	}{
		{company, &details{Category: "extractive"}, "licence"},
		{company, &details{Category: "extractive", Licence: "MINE-A"}, ""},
		{company, &details{Category: "foreign_branch", HeadOfficeCountry: "unknown"}, "head_office_country"},
		{company, &details{Category: "foreign_branch", HeadOfficeCountry: "AWAY"}, ""},
		{company, &details{Category: "non_profit"}, "exemption_evidence"},
		{company, &details{Category: "non_profit", ExemptionEvidence: "EX-1"}, ""},
		{company, &details{Category: "dormant", IncomeSources: []string{"employment"}}, "income_sources"},
		{company, &details{Category: "ordinary", PartnerCount: &two}, "partner_count"},
		{company, &details{Category: "business"}, "category"},
		{company, &details{Category: "ordinary", Total: &two}, "."},
		{partnership, nil, "category"},
		{partnership, &details{Category: "ordinary"}, "category"},
		{partnership, &details{Category: "partnership"}, "partner_count"},
		{partnership, &details{Category: "partnership", PartnerCount: &two}, ""},
		{person, &details{Category: "employee"}, "category"},
		{person, &details{Category: "business"}, "income_sources"},
		{person, &details{Category: "business", Licence: "MINE"}, "."},
		{person, &details{Category: "business", IncomeSources: []string{"rental", "rental"}}, "income_sources/1"},
		{person, &details{Category: "business", IncomeSources: []string{"other"}}, "income_sources/0"},
	} {
		issues := taxDetailIssues(tc.profile, []countrypack.TaxChoice{{Type: "income_tax", Details: tc.declaration}}, p)
		if tc.field == "" {
			if len(issues) > 0 {
				t.Errorf("%+v: %v", tc.declaration, issues)
			}
		} else if len(issues) == 0 || issues[0].Pointer != "/selections/0/details/"+tc.field && !(tc.field == "." && issues[0].Pointer == "/selections/0/details") {
			t.Errorf("%+v: wanted %s, got %v", tc.declaration, tc.field, issues)
		}
	}
}

func TestE15fPayrollBoundsAndWrongType(t *testing.T) {
	t.Parallel()
	p := e12aPack(t)
	zero, one, late, negative := 0, 1, 32, -1
	for _, tc := range []struct {
		code  string
		d     countrypack.RegistrationDetails
		valid bool
	}{
		{"paye", countrypack.RegistrationDetails{}, false},
		{"paye", countrypack.RegistrationDetails{Total: &one, Permanent: &one, Temporary: &zero, PayDay: &zero}, false},
		{"paye", countrypack.RegistrationDetails{Total: &one, Permanent: &one, Temporary: &zero, PayDay: &one}, true},
		{"paye", countrypack.RegistrationDetails{Total: &one, Permanent: &one, Temporary: &zero, PayDay: &late}, false},
		{"paye", countrypack.RegistrationDetails{Total: &one, Permanent: &one, Temporary: &negative, PayDay: &one}, false},
		{"paye", countrypack.RegistrationDetails{Total: &one, Permanent: &one, Temporary: &zero, PayDay: &one, Category: "ordinary"}, false},
		{"vat", countrypack.RegistrationDetails{Category: "ordinary"}, false},
	} {
		issues := taxDetailIssues(Profile{}, []countrypack.TaxChoice{{Type: tc.code, Details: &tc.d}}, p)
		if (len(issues) == 0) != tc.valid {
			t.Errorf("%+v: %v", tc, issues)
		}
	}
}
