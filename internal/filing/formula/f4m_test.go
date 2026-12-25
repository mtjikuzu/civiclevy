package formula_test

import (
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/filing/formula"
)

func f4mReconciliationDefinition(rule formula.ValidationRule) formula.Definition {
	return formula.Definition{
		Fields: []formula.Field{
			{ID: "total_paye_declared", Type: formula.FieldTypeMoney},
			{ID: "note", Type: formula.FieldTypeText},
		},
		Validations: []formula.ValidationRule{rule},
	}
}

func f4mReconciliationRule() formula.ValidationRule {
	return formula.ValidationRule{
		Kind: formula.ValidationMonthlyReconciliation, Tier: formula.TierPostFiling,
		Reason: "paye_annual_mismatch", Pointer: "/fields/total_paye_declared",
		Target: "total_paye_declared", SourceReturnType: "paye_monthly",
		SourceField: "total_paye_declared", Visibility: formula.VisibilityTaxpayer,
	}
}

func TestF4mMonthlyReconciliationReportsDifferenceAndMissingMonths(t *testing.T) {
	t.Parallel()
	policy := testPolicy()
	rule := f4mReconciliationRule()
	def := f4mReconciliationDefinition(rule)
	annual := map[string]any{
		"total_paye_declared": mustMoney(t, testCurrency, 15000000),
	}
	standing := formula.StandingPeriods{
		ReturnType: "paye_monthly",
		Sums: map[string]any{
			"total_paye_declared": mustMoney(t, testCurrency, 14400000),
		},
	}
	issues, err := formula.ValidatePostFiling(def, annual, nil, nil, policy, standing)
	if err != nil {
		t.Fatalf("ValidatePostFiling difference: %v", err)
	}
	f4mAssertOneIssue(t, issues, "150000.00", "144000.00", "6000.00")
	if issues[0].Visibility != formula.VisibilityTaxpayer {
		t.Fatalf("issue visibility = %q, want taxpayer", issues[0].Visibility)
	}
	if strings.Contains(issues[0].Detail, "missing") {
		t.Fatalf("difference detail unexpectedly names missing months: %q", issues[0].Detail)
	}

	missing := formula.StandingPeriods{
		ReturnType: "paye_monthly",
		Sums: map[string]any{
			"total_paye_declared": mustMoney(t, testCurrency, 14400000),
		},
		MissingMonths: []string{"2026-07", "2026-03"},
	}
	issues, err = formula.ValidatePostFiling(def, annual, nil, nil, policy, missing)
	if err != nil {
		t.Fatalf("ValidatePostFiling missing months: %v", err)
	}
	f4mAssertOneIssue(t, issues, "6000.00", "2026-03", "2026-07")
	if strings.Index(issues[0].Detail, "2026-03") > strings.Index(issues[0].Detail, "2026-07") {
		t.Fatalf("missing months are not sorted in detail %q", issues[0].Detail)
	}

	matching := formula.StandingPeriods{
		ReturnType: "paye_monthly",
		Sums: map[string]any{
			"total_paye_declared": mustMoney(t, testCurrency, 15000000),
		},
		MissingMonths: []string{"2026-09"},
	}
	zeroAnnual := map[string]any{"total_paye_declared": mustMoney(t, testCurrency, 15000000)}
	issues, err = formula.ValidatePostFiling(def, zeroAnnual, nil, nil, policy, matching)
	if err != nil {
		t.Fatalf("ValidatePostFiling missing only: %v", err)
	}
	f4mAssertOneIssue(t, issues, "matches", "2026-09")
}

func f4mAssertOneIssue(t *testing.T, issues []formula.Issue, want ...string) {
	t.Helper()
	if len(issues) != 1 {
		t.Fatalf("issues = %+v, want one", issues)
	}
	issue := issues[0]
	if issue.Reason != "paye_annual_mismatch" || issue.Tier != formula.TierPostFiling ||
		issue.Pointer != "/fields/total_paye_declared" {
		t.Fatalf("issue = %+v", issue)
	}
	for _, text := range want {
		if !strings.Contains(issue.Detail, text) {
			t.Fatalf("detail %q does not contain %q", issue.Detail, text)
		}
	}
}

func TestF4mMonthlyReconciliationMatchesAndSkips(t *testing.T) {
	t.Parallel()
	policy := testPolicy()
	def := f4mReconciliationDefinition(f4mReconciliationRule())
	annual := map[string]any{
		"total_paye_declared": mustMoney(t, testCurrency, 14400000),
	}
	standing := formula.StandingPeriods{
		ReturnType: "paye_monthly",
		Sums: map[string]any{
			"total_paye_declared": mustMoney(t, testCurrency, 14400000),
		},
	}
	issues, err := formula.ValidatePostFiling(def, annual, nil, nil, policy, standing)
	if err != nil || len(issues) != 0 {
		t.Fatalf("matching reconciliation = %+v, %v; want no issues", issues, err)
	}
	emptySums := formula.StandingPeriods{ReturnType: "paye_monthly"}
	issues, err = formula.ValidatePostFiling(def,
		map[string]any{"total_paye_declared": mustMoney(t, testCurrency, 0)},
		nil, nil, policy, emptySums)
	if err != nil || len(issues) != 0 {
		t.Fatalf("zero annual with empty sums = %+v, %v; want no issues", issues, err)
	}
	issues, err = formula.ValidatePostFiling(def,
		map[string]any{"total_paye_declared": mustMoney(t, testCurrency, 100)},
		nil, nil, policy, emptySums)
	if err != nil || len(issues) != 1 || !strings.Contains(issues[0].Detail, "1.00") {
		t.Fatalf("annual with missing sums = %+v, %v; want difference", issues, err)
	}
	if issues, err = formula.ValidatePostFiling(def, map[string]any{}, nil, nil,
		policy, standing); err != nil || len(issues) != 0 {
		t.Fatalf("missing annual field = %+v, %v; want skipped", issues, err)
	}
	if issues, err = formula.ValidatePostFiling(def, annual, nil, nil,
		policy, formula.StandingPeriods{ReturnType: "other"}); err != nil || len(issues) != 0 {
		t.Fatalf("missing source context = %+v, %v; want skipped", issues, err)
	}
	if issues, err = formula.Validate(def, annual, nil, nil, policy); err != nil || len(issues) != 0 {
		t.Fatalf("draft Validate monthly reconciliation = %+v, %v; want skipped", issues, err)
	}
}

func TestF4mMonthlyReconciliationRefusesWrongTypes(t *testing.T) {
	t.Parallel()
	policy := testPolicy()
	def := f4mReconciliationDefinition(f4mReconciliationRule())
	standing := formula.StandingPeriods{
		ReturnType: "paye_monthly",
		Sums: map[string]any{
			"total_paye_declared": mustMoney(t, testCurrency, 14400000),
		},
	}
	if _, err := formula.ValidatePostFiling(def,
		map[string]any{"total_paye_declared": "bad"}, nil, nil, policy, standing); err == nil {
		t.Fatal("annual non-money value = nil error, want refusal")
	}
	if _, err := formula.ValidatePostFiling(def,
		map[string]any{"total_paye_declared": mustMoney(t, testCurrency, 14400000)},
		nil, nil, policy, formula.StandingPeriods{
			ReturnType: "paye_monthly",
			Sums:       map[string]any{"total_paye_declared": int64(1)},
		}); err == nil {
		t.Fatal("standing non-money sum = nil error, want refusal")
	}
	if _, err := formula.ValidatePostFiling(def,
		map[string]any{"total_paye_declared": mustMoney(t, testCurrency, 14400000)},
		nil, nil, policy, formula.StandingPeriods{
			ReturnType: "paye_monthly",
			Sums: map[string]any{
				"total_paye_declared": mustMoney(t, "other", 14400000),
			},
		}); err == nil {
		t.Fatal("standing sum in another currency = nil error, want refusal")
	}
}

func TestF4mMonthlyReconciliationRuleValidationRefusals(t *testing.T) {
	t.Parallel()
	validInput := map[string]any{
		"total_paye_declared": mustMoney(t, testCurrency, 1),
	}
	cases := []struct {
		name string
		rule formula.ValidationRule
	}{
		{"wrong tier", func() formula.ValidationRule {
			rule := f4mReconciliationRule()
			rule.Tier = formula.TierWarning
			return rule
		}()},
		{"missing target", func() formula.ValidationRule {
			rule := f4mReconciliationRule()
			rule.Target = "missing"
			return rule
		}()},
		{"text target", func() formula.ValidationRule {
			rule := f4mReconciliationRule()
			rule.Target = "note"
			return rule
		}()},
		{"missing source return type", func() formula.ValidationRule {
			rule := f4mReconciliationRule()
			rule.SourceReturnType = ""
			return rule
		}()},
		{"missing source field", func() formula.ValidationRule {
			rule := f4mReconciliationRule()
			rule.SourceField = ""
			return rule
		}()},
		{"foreign field", func() formula.ValidationRule {
			rule := f4mReconciliationRule()
			rule.Left = "total_paye_declared"
			return rule
		}()},
		{"source fields on compare", formula.ValidationRule{
			Kind: formula.ValidationCompare, Tier: formula.TierBlocking,
			Reason: "r", Pointer: "/fields/total_paye_declared",
			Left: "total_paye_declared", Operator: "gte", Value: "0.00",
			SourceReturnType: "paye_monthly", SourceField: "total_paye_declared",
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			def := f4mReconciliationDefinition(tc.rule)
			if _, err := formula.Validate(def, validInput, nil, nil, testPolicy()); err == nil {
				t.Fatal("Validate invalid monthly_reconciliation = nil error, want refusal")
			}
		})
	}
}
