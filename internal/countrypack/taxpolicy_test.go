package countrypack

import (
	"slices"
	"testing"
)

func TestE13qCompanyAndIndividualIncomePolicies(t *testing.T) {
	t.Parallel()
	pack, err := loadMutated(t, func(m map[string]any) {
		taxes := obj(m, "taxes")
		types := arr(taxes, "types")
		setOff := obj(obj(m, "accounting"), "setOff")
		for _, code := range []string{"corporate", "personal", "gst", "withholding", "excise", "presumptive", "environmental", "customs"} {
			tax := TaxType{Code: code, Label: code, Eligibility: GuardEconomicActivity, Prerequisites: []string{}, Companions: []string{}, IndependentMoves: []string{}}
			switch code {
			case "corporate":
				tax.Eligibility = TaxTypeIncome
				tax.LegalForms = []string{"company"}
				tax.Provisional = true
				tax.Companions = []string{"gst"}
			case "personal":
				tax.Eligibility = TaxTypeIncome
				tax.IndividualOnly = true
			case "gst":
				tax.Eligibility = TaxTypeVAT
			case "customs":
				tax.Eligibility = TaxTypeCustomsExcise
			}
			types = append(types, tax)
			setOff["accountOrder"] = append(arr(setOff, "accountOrder"), code)
		}
		taxes["types"] = types
	})
	if err != nil {
		t.Fatal(err)
	}
	company := TaxChoiceFacts{Today: pack.ValidFrom, Resident: true, LegalForm: "company", SkipStart: true}
	individual := TaxChoiceFacts{Resident: true, Individual: true, SkipStart: true}
	for _, tc := range []struct {
		code        string
		facts       TaxChoiceFacts
		outcome     string
		provisional bool
	}{
		{"corporate", company, TaxOutcomeDirectlyEligible, true},
		{"personal", individual, TaxOutcomeDirectlyEligible, false},
		{"corporate", individual, TaxOutcomeRefused, true},
		{"personal", company, TaxOutcomeRefused, false},
		{"excise", company, TaxOutcomeRefused, false},
	} {
		d := pack.EvaluateTaxChoice(TaxChoice{Type: tc.code}, tc.facts)
		if d.Outcome != tc.outcome || d.Provisional != tc.provisional || d.RuleID != "tax."+tc.code {
			t.Fatal(d)
		}
		if tc.code == "corporate" && !slices.Equal(d.Companions, []string{"gst"}) {
			t.Fatal(d)
		}
	}
	company.EconomicActivity = true
	company.AnnualTurnover = pack.Taxes.VAT.DirectFrom
	company.ImportIntent = true
	for _, code := range []string{"gst", "withholding", "excise", "presumptive", "environmental", "customs"} {
		d := pack.EvaluateTaxChoice(TaxChoice{Type: code}, company)
		if d.Outcome != TaxOutcomeDirectlyEligible {
			t.Fatal(d)
		}
	}
}

func TestE13qInvalidTaxPoliciesFailAtLoad(t *testing.T) {
	t.Parallel()
	for key, value := range map[string]any{
		"eligibility": "unknown", "label": "", "prerequisites": []string{"missing"}, "companions": []string{TaxTypeIncome}, "independentMoves": []string{"active", "active"}, "code": " bad",
	} {
		_, err := loadMutated(t, func(m map[string]any) { arr(obj(m, "taxes"), "types")[0].(map[string]any)[key] = value })
		if err == nil {
			t.Fatalf("accepted invalid %s", key)
		}
	}
	for _, key := range []string{"companions", "prerequisites", "independentMoves"} {
		_, err := loadMutated(t, func(m map[string]any) { delete(arr(obj(m, "taxes"), "types")[0].(map[string]any), key) })
		if err == nil {
			t.Fatalf("accepted missing %s", key)
		}
	}
}

func TestE13qCataloguePreviewDoesNotRequestPrerequisites(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	pack.Taxes.Types[2].Prerequisites = []string{TaxTypeIncome}
	choices := []TaxChoice{{Type: TaxTypePAYE}, {Type: TaxTypeIncome}}
	facts := TaxChoiceFacts{Resident: true, EmployeeCount: 1, SkipStart: true}
	if d := pack.EvaluateTaxChoices(choices, facts, WithCataloguePreview(true))[0]; d.Outcome != TaxOutcomeRefused || !slices.Contains(d.Reasons, ReasonPrerequisiteMissing) {
		t.Fatal(d)
	}
	if d := pack.EvaluateTaxChoices(choices, facts, WithCataloguePreview(true), WithAvailableTypes([]string{TaxTypeIncome}))[0]; d.Outcome != TaxOutcomeDirectlyEligible {
		t.Fatal(d)
	}
}

func TestE13rRejectInvalidAccountPolicies(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		prefix   string
		branches bool
	}{{"bad prefix", false}, {"", true}, {"IT", true}} {
		_, err := loadMutated(t, func(m map[string]any) {
			income := arr(obj(m, "taxes"), "types")[0].(map[string]any)
			income["finPrefix"] = tc.prefix
			income["branchAccounts"] = tc.branches
		})
		if err == nil {
			t.Fatalf("accepted invalid policy %+v", tc)
		}
	}
}
