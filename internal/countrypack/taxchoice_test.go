package countrypack

import (
	"strings"
	"testing"
)

func containsReason(reasons []string, want string) bool {
	for _, reason := range reasons {
		if reason == want {
			return true
		}
	}
	return false
}

func TestTaxChoiceVATEligibilityBoundaries(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	cases := []struct {
		name              string
		turnover          string
		outcome           string
		reason            string
		voluntaryRequired bool
	}{
		{name: "below voluntary threshold", turnover: "99999.99", outcome: TaxOutcomeRefused, reason: ReasonTurnoverBelowVoluntary},
		{name: "at voluntary threshold", turnover: "100000", outcome: TaxOutcomeVoluntaryOnly, reason: ReasonTurnoverVoluntaryBand, voluntaryRequired: true},
		{name: "scaled voluntary threshold", turnover: "100000.00", outcome: TaxOutcomeVoluntaryOnly, reason: ReasonVoluntaryElectionNeeded, voluntaryRequired: true},
		{name: "below direct threshold", turnover: "499999.99", outcome: TaxOutcomeVoluntaryOnly, reason: ReasonTurnoverVoluntaryBand, voluntaryRequired: true},
		{name: "at direct threshold", turnover: "500000", outcome: TaxOutcomeDirectlyEligible, reason: ReasonTurnoverDirect},
		{name: "above direct threshold", turnover: "750000.00", outcome: TaxOutcomeDirectlyEligible, reason: ReasonTurnoverDirect},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			facts := TaxChoiceFacts{
				Resident: true, EconomicActivity: true, AnnualTurnover: tc.turnover,
				Initial: true, Today: "2026-06-15",
			}
			decision := pack.EvaluateTaxChoice(TaxChoice{Type: TaxTypeVAT}, facts)
			if decision.Outcome != tc.outcome || !containsReason(decision.Reasons, tc.reason) {
				t.Fatalf("decision = %+v, want outcome %q reason %q", decision, tc.outcome, tc.reason)
			}
			if decision.RuleID != TaxRuleVAT || decision.PackVersion != "EXAMPLE-1" || decision.RequestedStart != ReasonRequestedStartCompletion {
				t.Fatalf("decision metadata = %+v", decision)
			}
			if decision.VoluntaryRequired != tc.voluntaryRequired {
				t.Fatalf("voluntary required = %v, want %v", decision.VoluntaryRequired, tc.voluntaryRequired)
			}
		})
	}
}

func TestTaxChoiceTypeRequirementsAndSafeReasons(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	today := "2026-06-15"
	cases := []struct {
		name    string
		choice  TaxChoice
		facts   TaxChoiceFacts
		outcome string
		reason  string
		ruleID  string
	}{
		{
			name: "income tax resident without business", choice: TaxChoice{Type: TaxTypeIncome},
			facts:   TaxChoiceFacts{Resident: true, Initial: true, Today: today},
			outcome: TaxOutcomeDirectlyEligible, reason: ReasonResident, ruleID: TaxRuleIncome,
		},
		{
			name: "income tax non-resident refused", choice: TaxChoice{Type: TaxTypeIncome},
			facts:   TaxChoiceFacts{Resident: false, Initial: true, Today: today},
			outcome: TaxOutcomeRefused, reason: ReasonNotResident, ruleID: TaxRuleIncome,
		},
		{
			name: "VAT non-resident refused", choice: TaxChoice{Type: TaxTypeVAT},
			facts:   TaxChoiceFacts{Resident: false, EconomicActivity: true, AnnualTurnover: "500000.00", Initial: true, Today: today},
			outcome: TaxOutcomeRefused, reason: ReasonNotResident, ruleID: TaxRuleVAT,
		},
		{
			name: "VAT no economic activity refused", choice: TaxChoice{Type: TaxTypeVAT},
			facts:   TaxChoiceFacts{Resident: true, EconomicActivity: false, AnnualTurnover: "500000.00", Initial: true, Today: today},
			outcome: TaxOutcomeRefused, reason: ReasonNoEconomicActivity, ruleID: TaxRuleVAT,
		},
		{
			name: "VAT missing turnover refused", choice: TaxChoice{Type: TaxTypeVAT},
			facts:   TaxChoiceFacts{Resident: true, EconomicActivity: true, Initial: true, Today: today},
			outcome: TaxOutcomeRefused, reason: ReasonAnnualTurnoverMissing, ruleID: TaxRuleVAT,
		},
		{
			name: "VAT invalid turnover refused", choice: TaxChoice{Type: TaxTypeVAT},
			facts:   TaxChoiceFacts{Resident: true, EconomicActivity: true, AnnualTurnover: "many", Initial: true, Today: today},
			outcome: TaxOutcomeRefused, reason: ReasonAnnualTurnoverInvalid, ruleID: TaxRuleVAT,
		},
		{
			name: "PAYE no employees refused", choice: TaxChoice{Type: TaxTypePAYE},
			facts:   TaxChoiceFacts{Resident: true, EmployeeCount: 0, Initial: true, Today: today},
			outcome: TaxOutcomeRefused, reason: ReasonNoEmployees, ruleID: TaxRulePAYE,
		},
		{
			name: "PAYE non-resident employer refused", choice: TaxChoice{Type: TaxTypePAYE},
			facts:   TaxChoiceFacts{Resident: false, EmployeeCount: 2, Initial: true, Today: today},
			outcome: TaxOutcomeRefused, reason: ReasonNotResident, ruleID: TaxRulePAYE,
		},
		{
			name: "PAYE with employees eligible", choice: TaxChoice{Type: TaxTypePAYE},
			facts:   TaxChoiceFacts{Resident: true, EmployeeCount: 1, Initial: true, Today: today},
			outcome: TaxOutcomeDirectlyEligible, reason: ReasonEmployeesPresent, ruleID: TaxRulePAYE,
		},
		{
			name: "customs no trade intent refused", choice: TaxChoice{Type: TaxTypeCustomsExcise},
			facts:   TaxChoiceFacts{EconomicActivity: true, Initial: true, Today: today},
			outcome: TaxOutcomeRefused, reason: ReasonNoTradeIntent, ruleID: TaxRuleCustomsExcise,
		},
		{
			name: "customs no economic activity refused", choice: TaxChoice{Type: TaxTypeCustomsExcise},
			facts:   TaxChoiceFacts{EconomicActivity: false, ExportIntent: true, Initial: true, Today: today},
			outcome: TaxOutcomeRefused, reason: ReasonNoEconomicActivity, ruleID: TaxRuleCustomsExcise,
		},
		{
			name: "customs non-resident importer eligible", choice: TaxChoice{Type: TaxTypeCustomsExcise},
			facts:   TaxChoiceFacts{Resident: false, EconomicActivity: true, ImportIntent: true, Initial: true, Today: today},
			outcome: TaxOutcomeDirectlyEligible, reason: ReasonTradeIntent, ruleID: TaxRuleCustomsExcise,
		},
		{
			name: "customs resident exporter eligible", choice: TaxChoice{Type: TaxTypeCustomsExcise},
			facts:   TaxChoiceFacts{Resident: true, EconomicActivity: true, ExportIntent: true, Initial: true, Today: today},
			outcome: TaxOutcomeDirectlyEligible, reason: ReasonTradeIntent, ruleID: TaxRuleCustomsExcise,
		},
		{
			name: "unknown type refused", choice: TaxChoice{Type: "stamp_duty"},
			facts:   TaxChoiceFacts{Initial: true, Today: today},
			outcome: TaxOutcomeRefused, reason: ReasonTypeNotEnabled, ruleID: TaxRuleCatalogue,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			decision := pack.EvaluateTaxChoice(tc.choice, tc.facts)
			if decision.Outcome != tc.outcome || decision.RuleID != tc.ruleID || !containsReason(decision.Reasons, tc.reason) {
				t.Fatalf("decision = %+v, want outcome %q rule %q reason %q", decision, tc.outcome, tc.ruleID, tc.reason)
			}
			if strings.TrimSpace(decision.Type) == "" {
				t.Fatalf("empty decision type: %+v", decision)
			}
		})
	}

	extra := *pack
	extra.Taxes.Types = append(append([]TaxType{}, pack.Taxes.Types...), TaxType{Code: "local_levy", Label: "Local levy"})
	d := extra.EvaluateTaxChoice(TaxChoice{Type: "local_levy"}, TaxChoiceFacts{Initial: true, Today: today})
	if d.Outcome != TaxOutcomeRefused || !containsReason(d.Reasons, ReasonRuleUnavailable) {
		t.Fatalf("enabled type without rule = %+v", d)
	}
}

func TestTaxChoiceStartWindowAndPackValidity(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	today := "2026-06-15"
	cases := []struct {
		name    string
		start   string
		facts   TaxChoiceFacts
		pack    *Pack
		outcome string
		reason  string
	}{
		{name: "on completion initial", start: "", facts: TaxChoiceFacts{Initial: true, Today: today}, pack: pack, outcome: TaxOutcomeDirectlyEligible},
		{name: "on completion later refused", start: ReasonRequestedStartCompletion, facts: TaxChoiceFacts{Initial: false, Today: today}, pack: pack, outcome: TaxOutcomeRefused, reason: ReasonOnCompletionNotAllowed},
		{name: "today later", start: today, facts: TaxChoiceFacts{Initial: false, Today: today}, pack: pack, outcome: TaxOutcomeDirectlyEligible},
		{name: "horizon inclusive", start: "2026-09-13", facts: TaxChoiceFacts{Initial: false, Today: today}, pack: pack, outcome: TaxOutcomeDirectlyEligible},
		{name: "past horizon refused", start: "2026-09-14", facts: TaxChoiceFacts{Initial: false, Today: today}, pack: pack, outcome: TaxOutcomeRefused, reason: ReasonBeyondStartHorizon},
		{name: "backdated refused", start: "2026-06-14", facts: TaxChoiceFacts{Initial: false, Today: today}, pack: pack, outcome: TaxOutcomeRefused, reason: ReasonBackdatedStart},
		{name: "invalid date refused", start: "2026-02-30", facts: TaxChoiceFacts{Initial: true, Today: today}, pack: pack, outcome: TaxOutcomeRefused, reason: ReasonInvalidStartDate},
		{name: "invalid today refused", start: today, facts: TaxChoiceFacts{Initial: false, Today: "bad"}, pack: pack, outcome: TaxOutcomeRefused, reason: ReasonInvalidStartDate},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			facts := tc.facts
			facts.Resident = true
			facts.EconomicActivity = true
			facts.AnnualTurnover = "500000.00"
			decision := tc.pack.EvaluateTaxChoice(TaxChoice{Type: TaxTypeVAT, RequestedStart: tc.start}, facts)
			if decision.Outcome != tc.outcome {
				t.Fatalf("decision = %+v, want outcome %q", decision, tc.outcome)
			}
			if tc.reason != "" && !containsReason(decision.Reasons, tc.reason) {
				t.Fatalf("decision reasons = %v, want %q", decision.Reasons, tc.reason)
			}
		})
	}

	assertTaxChoicePackValidity(t, pack, today)
	skip := pack.EvaluateTaxChoice(TaxChoice{Type: TaxTypeVAT, RequestedStart: ReasonRequestedStartCompletion}, TaxChoiceFacts{
		Resident: true, EconomicActivity: true, AnnualTurnover: "500000.00", Initial: false, Today: today, SkipStart: true,
	})
	if skip.Outcome != TaxOutcomeDirectlyEligible {
		t.Fatalf("skip start evaluation = %+v", skip)
	}
	all := pack.EvaluateTaxChoices([]TaxChoice{{Type: TaxTypeIncome}, {Type: TaxTypePAYE}}, TaxChoiceFacts{Resident: true, EmployeeCount: 1, Initial: true, Today: today})
	if len(all) != 2 || all[0].Outcome != TaxOutcomeDirectlyEligible || all[1].Outcome != TaxOutcomeDirectlyEligible {
		t.Fatalf("batch decisions = %+v", all)
	}
}

func assertTaxChoicePackValidity(t *testing.T, pack *Pack, today string) {
	t.Helper()
	shortPack := *pack
	shortPack.ValidUntil = "2026-06-20"
	extra := shortPack.EvaluateTaxChoice(TaxChoice{Type: TaxTypeVAT, RequestedStart: "2026-06-21"}, TaxChoiceFacts{Resident: true, EconomicActivity: true, Initial: false, Today: today})
	if extra.Outcome != TaxOutcomeRefused || !containsReason(extra.Reasons, ReasonOutsidePackValidity) {
		t.Fatalf("outside pack validity = %+v", extra)
	}
	inactive := *pack
	inactive.ValidUntil = "2026-06-01"
	onCompletion := inactive.EvaluateTaxChoice(TaxChoice{Type: TaxTypeVAT, RequestedStart: ReasonRequestedStartCompletion}, TaxChoiceFacts{Resident: true, EconomicActivity: true, Initial: true, Today: today})
	if onCompletion.Outcome != TaxOutcomeRefused || !containsReason(onCompletion.Reasons, ReasonOutsidePackValidity) {
		t.Fatalf("on completion outside validity = %+v", onCompletion)
	}
}

func TestE13kSimplifiedScopeOverridesOrdinaryEligibility(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	facts := TaxChoiceFacts{SimplifiedVATOnly: true, Resident: true, EmployeeCount: 10, EconomicActivity: true, ImportIntent: true, SkipStart: true}
	for code, want := range map[string]string{
		TaxTypeVAT:           TaxOutcomeDirectlyEligible,
		TaxTypeIncome:        TaxOutcomeRefused,
		TaxTypePAYE:          TaxOutcomeRefused,
		TaxTypeCustomsExcise: TaxOutcomeRefused,
	} {
		decision := pack.EvaluateTaxChoice(TaxChoice{Type: code}, facts)
		if decision.Outcome != want || decision.RuleID != "tax.digital_vat" || decision.PackVersion != pack.Edition || !containsReason(decision.Reasons, "simplified_vat_only") {
			t.Errorf("%s: %+v", code, decision)
		}
	}
}
