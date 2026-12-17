package countrypack

import (
	"reflect"
	"testing"
)

func intPtr(v int) *int { return &v }

func TestR12aRiskRefundRuleBoundaryAndWindow(t *testing.T) {
	t.Parallel()
	pack, err := Load(validPackBytes(t), testClock())
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	cases := []struct {
		name    string
		facts   RiskFacts
		outcome string
		reasons []string
	}{
		{
			name: "threshold inclusive",
			facts: RiskFacts{
				Kind: PartyKindIndividual, ImportIntent: true,
				FirstImportIntentOn: "2026-06-15", ExpectedRefund: "50000.00", AssessedOn: "2026-06-15",
			},
			outcome: RiskOutcomeReview,
			reasons: []string{ReasonNewImporterExpectedRefund},
		},
		{
			name: "below threshold does not fire",
			facts: RiskFacts{
				Kind: PartyKindIndividual, ImportIntent: true,
				FirstImportIntentOn: "2026-06-15", ExpectedRefund: "49999.99", AssessedOn: "2026-06-15",
			},
			outcome: RiskOutcomeStandard,
			reasons: []string{},
		},
		{
			name: "last day inside ninety day window",
			facts: RiskFacts{
				Kind: PartyKindIndividual, ImportIntent: true,
				FirstImportIntentOn: "2026-03-18", ExpectedRefund: "50000.00", AssessedOn: "2026-06-15",
			},
			outcome: RiskOutcomeReview,
			reasons: []string{ReasonNewImporterExpectedRefund},
		},
		{
			name: "window elapses after ninety days",
			facts: RiskFacts{
				Kind: PartyKindIndividual, ImportIntent: true,
				FirstImportIntentOn: "2026-03-17", ExpectedRefund: "50000.00", AssessedOn: "2026-06-15",
			},
			outcome: RiskOutcomeStandard,
			reasons: []string{},
		},
		{
			name: "missing first import date defaults to first approval day",
			facts: RiskFacts{
				Kind: PartyKindIndividual, ImportIntent: true,
				ExpectedRefund: "50000.00", AssessedOn: "2026-06-15",
			},
			outcome: RiskOutcomeReview,
			reasons: []string{ReasonNewImporterExpectedRefund},
		},
		{
			name: "missing expected refund never satisfies positive refund",
			facts: RiskFacts{
				Kind: PartyKindIndividual, ImportIntent: true,
				FirstImportIntentOn: "2026-06-15", AssessedOn: "2026-06-15",
			},
			outcome: RiskOutcomeStandard,
			reasons: []string{},
		},
		{
			name: "non importer does not fire refund rule",
			facts: RiskFacts{
				Kind: PartyKindIndividual, ImportIntent: false,
				FirstImportIntentOn: "2026-06-15", ExpectedRefund: "50000.00", AssessedOn: "2026-06-15",
			},
			outcome: RiskOutcomeStandard,
			reasons: []string{},
		},
		{
			name: "invalid expected refund does not fire",
			facts: RiskFacts{
				Kind: PartyKindIndividual, ImportIntent: true,
				FirstImportIntentOn: "2026-06-15", ExpectedRefund: "not-money", AssessedOn: "2026-06-15",
			},
			outcome: RiskOutcomeStandard,
			reasons: []string{},
		},
		{
			name: "invalid first import date does not fire",
			facts: RiskFacts{
				Kind: PartyKindIndividual, ImportIntent: true,
				FirstImportIntentOn: "bad-date", ExpectedRefund: "50000.00", AssessedOn: "2026-06-15",
			},
			outcome: RiskOutcomeStandard,
			reasons: []string{},
		},
		{
			name: "missing assessed date does not fire refund",
			facts: RiskFacts{
				Kind: PartyKindIndividual, ImportIntent: true,
				FirstImportIntentOn: "2026-06-15", ExpectedRefund: "50000.00",
			},
			outcome: RiskOutcomeStandard,
			reasons: []string{},
		},
		{
			name: "future first import date is not current window",
			facts: RiskFacts{
				Kind: PartyKindIndividual, ImportIntent: true,
				FirstImportIntentOn: "2026-06-16", ExpectedRefund: "50000.00", AssessedOn: "2026-06-15",
			},
			outcome: RiskOutcomeStandard,
			reasons: []string{},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			decision := pack.EvaluateRisk(tc.facts)
			if decision.Outcome != tc.outcome || !reflect.DeepEqual(decision.Reasons, tc.reasons) {
				t.Fatalf("decision = %+v, want outcome %q reasons %v", decision, tc.outcome, tc.reasons)
			}
			if decision.RuleID != RuleRisk || decision.PackVersion != pack.Edition {
				t.Fatalf("decision provenance = %+v", decision)
			}
		})
	}
}

func TestR12aRiskShellRuleAndMissingInputs(t *testing.T) {
	t.Parallel()
	pack, err := Load(validPackBytes(t), testClock())
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	zero := 0
	one := 1
	cases := []struct {
		name    string
		facts   RiskFacts
		outcome string
		reasons []string
	}{
		{
			name: "newly incorporated shell fires",
			facts: RiskFacts{
				Kind: PartyKindOrganisation, IncorporationDate: "2026-05-17",
				EmployeeCount: &zero, AnnualTurnover: "0.00", AssessedOn: "2026-06-15",
			},
			outcome: RiskOutcomeReview,
			reasons: []string{ReasonPossibleShellCompany},
		},
		{
			name: "age thirty days does not fire",
			facts: RiskFacts{
				Kind: PartyKindOrganisation, IncorporationDate: "2026-05-16",
				EmployeeCount: &zero, AnnualTurnover: "0.00", AssessedOn: "2026-06-15",
			},
			outcome: RiskOutcomeStandard,
			reasons: []string{},
		},
		{
			name: "future incorporation date does not fire",
			facts: RiskFacts{
				Kind: PartyKindOrganisation, IncorporationDate: "2026-06-16",
				EmployeeCount: &zero, AnnualTurnover: "0.00", AssessedOn: "2026-06-15",
			},
			outcome: RiskOutcomeStandard,
			reasons: []string{},
		},
		{
			name: "missing employee count does not fire",
			facts: RiskFacts{
				Kind: PartyKindOrganisation, IncorporationDate: "2026-06-01",
				AnnualTurnover: "0.00", AssessedOn: "2026-06-15",
			},
			outcome: RiskOutcomeStandard,
			reasons: []string{},
		},
		{
			name: "missing turnover does not fire",
			facts: RiskFacts{
				Kind: PartyKindOrganisation, IncorporationDate: "2026-06-01",
				EmployeeCount: &zero, AssessedOn: "2026-06-15",
			},
			outcome: RiskOutcomeStandard,
			reasons: []string{},
		},
		{
			name: "positive employee count does not fire",
			facts: RiskFacts{
				Kind: PartyKindOrganisation, IncorporationDate: "2026-06-01",
				EmployeeCount: &one, AnnualTurnover: "0.00", AssessedOn: "2026-06-15",
			},
			outcome: RiskOutcomeStandard,
			reasons: []string{},
		},
		{
			name: "positive turnover does not fire",
			facts: RiskFacts{
				Kind: PartyKindOrganisation, IncorporationDate: "2026-06-01",
				EmployeeCount: &zero, AnnualTurnover: "1.00", AssessedOn: "2026-06-15",
			},
			outcome: RiskOutcomeStandard,
			reasons: []string{},
		},
		{
			name: "invalid turnover does not fire",
			facts: RiskFacts{
				Kind: PartyKindOrganisation, IncorporationDate: "2026-06-01",
				EmployeeCount: &zero, AnnualTurnover: "zero", AssessedOn: "2026-06-15",
			},
			outcome: RiskOutcomeStandard,
			reasons: []string{},
		},
		{
			name: "individual never fires shell",
			facts: RiskFacts{
				Kind: PartyKindIndividual, IncorporationDate: "2026-06-01",
				EmployeeCount: &zero, AnnualTurnover: "0.00", AssessedOn: "2026-06-15",
			},
			outcome: RiskOutcomeStandard,
			reasons: []string{},
		},
		{
			name: "missing incorporation date does not fire",
			facts: RiskFacts{
				Kind:          PartyKindOrganisation,
				EmployeeCount: &zero, AnnualTurnover: "0.00", AssessedOn: "2026-06-15",
			},
			outcome: RiskOutcomeStandard,
			reasons: []string{},
		},
		{
			name: "invalid incorporation date does not fire",
			facts: RiskFacts{
				Kind: PartyKindOrganisation, IncorporationDate: "bad",
				EmployeeCount: &zero, AnnualTurnover: "0.00", AssessedOn: "2026-06-15",
			},
			outcome: RiskOutcomeStandard,
			reasons: []string{},
		},
		{
			name: "missing assessed date does not fire shell",
			facts: RiskFacts{
				Kind: PartyKindOrganisation, IncorporationDate: "2026-06-01",
				EmployeeCount: &zero, AnnualTurnover: "0.00",
			},
			outcome: RiskOutcomeStandard,
			reasons: []string{},
		},
		{
			name: "both independent rules collect every reason",
			facts: RiskFacts{
				Kind: PartyKindOrganisation, ImportIntent: true,
				FirstImportIntentOn: "2026-06-01", ExpectedRefund: "50000.00",
				IncorporationDate: "2026-06-01", EmployeeCount: intPtr(0),
				AnnualTurnover: "0.00", AssessedOn: "2026-06-15",
			},
			outcome: RiskOutcomeReview,
			reasons: []string{ReasonNewImporterExpectedRefund, ReasonPossibleShellCompany},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			decision := pack.EvaluateRisk(tc.facts)
			if decision.Outcome != tc.outcome || !reflect.DeepEqual(decision.Reasons, tc.reasons) {
				t.Fatalf("decision = %+v, want outcome %q reasons %v", decision, tc.outcome, tc.reasons)
			}
		})
	}
}

func TestR12aRiskUsesPackThresholds(t *testing.T) {
	t.Parallel()
	pack, err := loadMutated(t, func(m map[string]any) {
		risk := obj(m, "risk")
		risk["refundFlagThreshold"] = "100.00"
	})
	if err != nil {
		t.Fatalf("load mutated pack: %v", err)
	}
	facts := RiskFacts{
		Kind: PartyKindIndividual, ImportIntent: true,
		FirstImportIntentOn: "2026-06-15", ExpectedRefund: "100.00", AssessedOn: "2026-06-15",
	}
	if decision := pack.EvaluateRisk(facts); decision.Outcome != RiskOutcomeReview {
		t.Fatalf("configured threshold decision = %+v", decision)
	}
}
