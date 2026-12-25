package formula_test

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/filing/formula"
)

func f4kHistoryDefinition(rule formula.ValidationRule) formula.Definition {
	return formula.Definition{
		Fields: []formula.Field{
			{ID: "sales", Type: formula.FieldTypeMoney},
			{ID: "count", Type: formula.FieldTypeWholeNumber},
			{ID: "note", Type: formula.FieldTypeText},
		},
		Validations: []formula.ValidationRule{rule},
	}
}

func f4kHistoryRule(visibility string) formula.ValidationRule {
	return formula.ValidationRule{
		Kind: formula.ValidationHistoryAverage, Tier: formula.TierPostFiling,
		Reason: "sales_above_average", Pointer: "/fields/sales", Left: "sales",
		Operator: "lte", Periods: 3, Visibility: visibility,
	}
}

func TestF4kHistoryAverageTripsSkipsAndDefaultsPeriods(t *testing.T) {
	t.Parallel()
	policy := testPolicy()
	rule := f4kHistoryRule(formula.VisibilityOfficer)
	def := f4kHistoryDefinition(rule)
	inputs := map[string]any{"sales": mustMoney(t, testCurrency, 40000000)}
	history := map[string][]any{
		"sales": {
			mustMoney(t, testCurrency, 10000000),
			mustMoney(t, testCurrency, 10000000),
			mustMoney(t, testCurrency, 10000000),
		},
	}
	issues, err := formula.ValidatePostFiling(def, inputs, nil, history, policy)
	if err != nil {
		t.Fatalf("ValidatePostFiling trips: %v", err)
	}
	assertIssue(t, issues, "sales_above_average", formula.TierPostFiling,
		"/fields/sales")
	if issues[0].Visibility != formula.VisibilityOfficer {
		t.Fatalf("issue visibility = %q, want officer", issues[0].Visibility)
	}
	if issues[0].Detail == "" {
		t.Fatal("history_average issue has empty detail")
	}

	within := map[string]any{"sales": mustMoney(t, testCurrency, 10000000)}
	issues, err = formula.ValidatePostFiling(def, within, nil, history, policy)
	if err != nil || len(issues) != 0 {
		t.Fatalf("within average = %+v, %v; want no issues", issues, err)
	}
	if issues, err = formula.ValidatePostFiling(def, inputs, nil,
		map[string][]any{"sales": history["sales"][:2]}, policy); err != nil || len(issues) != 0 {
		t.Fatalf("short history = %+v, %v; want skipped", issues, err)
	}
	if issues, err = formula.ValidatePostFiling(def, map[string]any{}, nil,
		history, policy); err != nil || len(issues) != 0 {
		t.Fatalf("missing current value = %+v, %v; want skipped", issues, err)
	}
	defaultRule := rule
	defaultRule.Periods = 0
	issues, err = formula.ValidatePostFiling(f4kHistoryDefinition(defaultRule),
		inputs, nil, history, policy)
	if err != nil || len(issues) != 1 {
		t.Fatalf("default periods = %+v, %v; want one issue", issues, err)
	}
}

func TestF4kHistoryAverageWholeNumberAndRefusals(t *testing.T) {
	t.Parallel()
	policy := testPolicy()
	wholeRule := formula.ValidationRule{
		Kind: formula.ValidationHistoryAverage, Tier: formula.TierPostFiling,
		Reason: "count_outlier", Pointer: "/fields/count", Left: "count",
		Operator: "gte", Periods: 2, Visibility: formula.VisibilityTaxpayer,
	}
	def := f4kHistoryDefinition(wholeRule)
	history := map[string][]any{"count": {int64(4), int64(4)}}
	issues, err := formula.ValidatePostFiling(def, map[string]any{"count": int64(1)},
		nil, history, policy)
	if err != nil || len(issues) != 1 || issues[0].Visibility != formula.VisibilityTaxpayer {
		t.Fatalf("whole history average = %+v, %v; want one taxpayer issue", issues, err)
	}
	if issues, err = formula.ValidatePostFiling(def, map[string]any{"count": int64(5)},
		nil, history, policy); err != nil || len(issues) != 0 {
		t.Fatalf("whole within average = %+v, %v; want none", issues, err)
	}

	moneyRule := f4kHistoryRule(formula.VisibilityOfficer)
	moneyDef := f4kHistoryDefinition(moneyRule)
	inputs := map[string]any{"sales": mustMoney(t, testCurrency, 40000000)}
	if _, err := formula.ValidatePostFiling(moneyDef, inputs, nil,
		map[string][]any{"sales": {int64(1), int64(1), int64(1)}}, policy); err == nil {
		t.Fatal("money history with whole numbers = nil error, want refusal")
	}
	if _, err := formula.ValidatePostFiling(moneyDef, inputs, nil,
		map[string][]any{"sales": {
			mustMoney(t, "other", 1), mustMoney(t, "other", 1), mustMoney(t, "other", 1),
		}}, policy); err == nil {
		t.Fatal("money history with another currency = nil error, want refusal")
	}
	if _, err := formula.ValidatePostFiling(def, map[string]any{"count": int64(1)}, nil,
		map[string][]any{"count": {int64(1), mustMoney(t, testCurrency, 1)}}, policy); err == nil {
		t.Fatal("whole history with money = nil error, want refusal")
	}
	textRule := formula.ValidationRule{
		Kind: formula.ValidationHistoryAverage, Tier: formula.TierPostFiling,
		Reason: "note_history", Pointer: "/fields/note", Left: "note",
		Operator: "eq", Visibility: formula.VisibilityOfficer,
	}
	if _, err := formula.ValidatePostFiling(
		f4kHistoryDefinition(textRule),
		map[string]any{"note": "x"}, nil,
		map[string][]any{"note": {"a", "b", "c"}}, policy); err == nil {
		t.Fatal("text history_average = nil error, want refusal")
	}

	// Draft validation runs with no history and skips the rule rather than
	// erroring; post-filing validation drops failing rules of other tiers.
	issues, err = formula.Validate(moneyDef, inputs, nil, nil, policy)
	if err != nil || len(issues) != 0 {
		t.Fatalf("draft Validate history_average = %+v, %v; want skipped", issues, err)
	}
	mixed := formula.Definition{
		Fields: moneyDef.Fields,
		Validations: []formula.ValidationRule{
			{Kind: formula.ValidationCompare, Tier: formula.TierBlocking,
				Reason: "non_negative", Pointer: "/fields/sales", Left: "sales",
				Operator: "gte", Value: "0.00"},
		},
	}
	issues, err = formula.ValidatePostFiling(mixed,
		map[string]any{"sales": mustMoney(t, testCurrency, -1)}, nil, nil, policy)
	if err != nil || len(issues) != 0 {
		t.Fatalf("ValidatePostFiling other tier = %+v, %v; want filtered", issues, err)
	}
}

func TestF4kHistoryAverageRuleValidationRefusals(t *testing.T) {
	t.Parallel()
	base := f4kHistoryDefinition(f4kHistoryRule(formula.VisibilityOfficer))
	validInput := map[string]any{"sales": mustMoney(t, testCurrency, 1)}
	cases := []struct {
		name string
		rule formula.ValidationRule
	}{
		{"missing visibility", func() formula.ValidationRule {
			r := f4kHistoryRule("")
			return r
		}()},
		{"visibility on blocking", formula.ValidationRule{
			Kind: formula.ValidationCompare, Tier: formula.TierBlocking,
			Reason: "r", Pointer: "/fields/sales", Left: "sales",
			Operator: "gte", Value: "0.00", Visibility: formula.VisibilityOfficer,
		}},
		{"wrong tier", formula.ValidationRule{
			Kind: formula.ValidationHistoryAverage, Tier: formula.TierWarning,
			Reason: "r", Pointer: "/fields/sales", Left: "sales",
			Operator: "gt", Visibility: "",
		}},
		{"unknown left", formula.ValidationRule{
			Kind: formula.ValidationHistoryAverage, Tier: formula.TierPostFiling,
			Reason: "r", Pointer: "/fields/sales", Left: "missing",
			Operator: "gt", Visibility: formula.VisibilityOfficer,
		}},
		{"text left", formula.ValidationRule{
			Kind: formula.ValidationHistoryAverage, Tier: formula.TierPostFiling,
			Reason: "r", Pointer: "/fields/note", Left: "note",
			Operator: "gt", Visibility: formula.VisibilityOfficer,
		}},
		{"bad operator", formula.ValidationRule{
			Kind: formula.ValidationHistoryAverage, Tier: formula.TierPostFiling,
			Reason: "r", Pointer: "/fields/sales", Left: "sales",
			Operator: "like", Visibility: formula.VisibilityOfficer,
		}},
		{"negative periods", formula.ValidationRule{
			Kind: formula.ValidationHistoryAverage, Tier: formula.TierPostFiling,
			Reason: "r", Pointer: "/fields/sales", Left: "sales",
			Operator: "gt", Periods: -1, Visibility: formula.VisibilityOfficer,
		}},
		{"extra right", formula.ValidationRule{
			Kind: formula.ValidationHistoryAverage, Tier: formula.TierPostFiling,
			Reason: "r", Pointer: "/fields/sales", Left: "sales", Right: "sales",
			Operator: "gt", Visibility: formula.VisibilityOfficer,
		}},
		{"periods on compare", formula.ValidationRule{
			Kind: formula.ValidationCompare, Tier: formula.TierBlocking,
			Reason: "r", Pointer: "/fields/sales", Left: "sales",
			Operator: "gte", Value: "0.00", Periods: 2,
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			def := base
			def.Validations = []formula.ValidationRule{tc.rule}
			if _, err := formula.Validate(def, validInput, nil, nil, testPolicy()); err == nil {
				t.Fatal("Validate invalid history_average definition = nil error, want refusal")
			}
		})
	}
}
