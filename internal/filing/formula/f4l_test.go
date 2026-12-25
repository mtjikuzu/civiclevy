package formula_test

import (
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing/formula"
)

func f4lTINDefinition(rules ...formula.ValidationRule) formula.Definition {
	return formula.Definition{Validations: rules}
}

func f4lTINRule() formula.ValidationRule {
	return formula.ValidationRule{
		Kind: formula.ValidationTINFormat, Tier: formula.TierBlocking,
		Reason: "tin_format", Pointer: "/schedules/employees/rows/{row}/employee_tin",
		Schedule: "employees", Column: "employee_tin",
	}
}

func TestF4lFormulaTINFormatReportsEveryFailingRow(t *testing.T) {
	t.Parallel()
	policy := testPolicy()
	policy.TINValid = func(s string) bool {
		return len(s) == 9 && s[0] == '0'
	}
	def := f4lTINDefinition(f4lTINRule())
	schedules := map[string][]map[string]any{
		"employees": {
			{"employee_tin": "000000012"},
			{"employee_tin": "bad"},
			{"employee_tin": "123456789"},
		},
	}
	issues, err := formula.Validate(def, nil, nil, schedules, policy)
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if len(issues) != 2 {
		t.Fatalf("issues = %+v, want 2", issues)
	}
	for i, issue := range issues {
		wantPointer := "/schedules/employees/rows/" + string(rune('2'+i)) + "/employee_tin"
		if issue.Reason != "tin_format" || issue.Tier != formula.TierBlocking ||
			issue.Pointer != wantPointer || issue.Detail == "" {
			t.Fatalf("issue %d = %+v, want tin_format at %s with detail", i, issue, wantPointer)
		}
	}
	schedules["employees"] = schedules["employees"][:1]
	issues, err = formula.Validate(def, nil, nil, schedules, policy)
	if err != nil || len(issues) != 0 {
		t.Fatalf("valid tin_format = %+v, %v; want no issues", issues, err)
	}
	issues, err = formula.Validate(def, nil, nil, nil, policy)
	if err != nil || len(issues) != 0 {
		t.Fatalf("missing schedule = %+v, %v; want skipped", issues, err)
	}
}

func TestF4lFormulaTINFormatRefusesMissingValidatorAndBadRows(t *testing.T) {
	t.Parallel()
	def := f4lTINDefinition(f4lTINRule())
	rows := map[string][]map[string]any{"employees": {{"employee_tin": "000000012"}}}
	if _, err := formula.Validate(def, nil, nil, rows, testPolicy()); err == nil ||
		!strings.Contains(err.Error(), "TIN validator") {
		t.Fatalf("missing validator error = %v, want TIN validator refusal", err)
	}
	policy := testPolicy()
	policy.TINValid = func(string) bool { return true }
	missingCell := map[string][]map[string]any{"employees": {{"other": "x"}}}
	if _, err := formula.Validate(def, nil, nil, missingCell, policy); err == nil ||
		!strings.Contains(err.Error(), "missing employee_tin") {
		t.Fatalf("missing cell error = %v, want missing column refusal", err)
	}
	notText := map[string][]map[string]any{"employees": {{"employee_tin": int64(1)}}}
	if _, err := formula.Validate(def, nil, nil, notText, policy); err == nil ||
		!strings.Contains(err.Error(), "is not text") {
		t.Fatalf("non-text cell error = %v, want type refusal", err)
	}
}

func TestF4lFormulaRejectsInvalidTINFormatDefinitions(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		rule formula.ValidationRule
		want string
	}{
		{"warning tier", func() formula.ValidationRule {
			rule := f4lTINRule()
			rule.Tier = formula.TierWarning
			return rule
		}(), "requires blocking tier"},
		{"missing schedule", func() formula.ValidationRule {
			rule := f4lTINRule()
			rule.Schedule = ""
			return rule
		}(), "needs schedule and column"},
		{"missing column", func() formula.ValidationRule {
			rule := f4lTINRule()
			rule.Column = ""
			return rule
		}(), "needs schedule and column"},
		{"foreign target", func() formula.ValidationRule {
			rule := f4lTINRule()
			rule.Target = "total"
			return rule
		}(), "has fields for another kind"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := formula.Validate(f4lTINDefinition(tc.rule), nil, nil, nil, testPolicy())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Validate error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestF4lFormulaUsesThePackTINFormatKind(t *testing.T) {
	t.Parallel()
	if formula.ValidationTINFormat != countrypack.ValidationKindTINFormat {
		t.Fatalf("formula kind %q != pack kind %q",
			formula.ValidationTINFormat, countrypack.ValidationKindTINFormat)
	}
}
