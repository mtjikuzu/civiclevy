package countrypack

import (
	"strings"
	"testing"
)

func f4kHistoryRuleMap(tier string) map[string]any {
	rule := f1hRule(ValidationKindHistoryAverage, tier, "sales_above_average",
		"/fields/box_01_std_sales")
	set(rule, "left", "box_01_std_sales")
	set(rule, "operator", "lte")
	set(rule, "periods", 3)
	set(rule, "visibility", ValidationVisibilityTaxpayer)
	return rule
}

func TestF4kLoaderAcceptsHistoryAverageWithVisibility(t *testing.T) {
	t.Parallel()
	pack, err := f1fLoad(t, func(_ map[string]any, defs map[string]map[string]any) {
		def := defs[f1fVATFileOne]
		set(def, "validations", append(f1hValidations(def), f4kHistoryRuleMap(ValidationTierPostFiling)))
	})
	if err != nil {
		t.Fatalf("load history_average rule: %v", err)
	}
	def, ok := pack.ReturnDefinition("vat_monthly", "2026-12-01")
	if !ok || len(def.Validations) != 3 {
		t.Fatalf("validations = %+v, %v; want 3", def.Validations, ok)
	}
	rule := def.Validations[2]
	if rule.Kind != ValidationKindHistoryAverage || rule.Tier != ValidationTierPostFiling ||
		rule.Reason != "sales_above_average" || rule.Left != "box_01_std_sales" ||
		rule.Operator != "lte" || rule.Periods != 3 ||
		rule.Visibility != ValidationVisibilityTaxpayer {
		t.Fatalf("history_average rule = %+v", rule)
	}
}

func TestF4kLoaderRejectsInvalidVisibilityAndHistoryAverageRules(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(t *testing.T, def map[string]any)
		want   string
	}{
		{
			name: "post-filing rule without visibility",
			mutate: func(_ *testing.T, def map[string]any) {
				rule := f1hRule(ValidationKindCompare, ValidationTierPostFiling,
					"no_visibility", "/fields/box_01_std_sales")
				set(rule, "left", "box_01_std_sales")
				set(rule, "operator", "gte")
				set(rule, "value", "0.00")
				set(def, "validations", append(f1hValidations(def), rule))
			},
			want: "needs visibility",
		},
		{
			name: "post-filing rule with unknown visibility",
			mutate: func(_ *testing.T, def map[string]any) {
				rule := f4kHistoryRuleMap(ValidationTierPostFiling)
				set(rule, "visibility", "public")
				set(def, "validations", append(f1hValidations(def), rule))
			},
			want: "needs visibility",
		},
		{
			name: "blocking rule with visibility",
			mutate: func(_ *testing.T, def map[string]any) {
				rule := f1hRule(ValidationKindCompare, ValidationTierBlocking,
					"blocking_visibility", "/fields/box_01_std_sales")
				set(rule, "left", "box_01_std_sales")
				set(rule, "operator", "gte")
				set(rule, "value", "0.00")
				set(rule, "visibility", ValidationVisibilityOfficer)
				set(def, "validations", append(f1hValidations(def), rule))
			},
			want: "visibility applies only",
		},
		{
			name: "history_average outside post-filing tier",
			mutate: func(_ *testing.T, def map[string]any) {
				rule := f4kHistoryRuleMap(ValidationTierBlocking)
				delete(rule, "visibility")
				set(def, "validations", append(f1hValidations(def), rule))
			},
			want: "requires post-filing tier",
		},
		{
			name: "history_average unknown left field",
			mutate: func(_ *testing.T, def map[string]any) {
				rule := f4kHistoryRuleMap(ValidationTierPostFiling)
				set(rule, "left", "missing")
				set(def, "validations", append(f1hValidations(def), rule))
			},
			want: "unknown left field",
		},
		{
			name: "history_average text left field",
			mutate: func(_ *testing.T, def map[string]any) {
				set(def, "fields", append(arr(def, "fields"), map[string]any{
					"id": "note", "type": "text", "required": false,
				}))
				rule := f4kHistoryRuleMap(ValidationTierPostFiling)
				set(rule, "left", "note")
				set(def, "validations", append(f1hValidations(def), rule))
			},
			want: "left field must be numeric",
		},
		{
			name: "history_average unsupported operator",
			mutate: func(_ *testing.T, def map[string]any) {
				rule := f4kHistoryRuleMap(ValidationTierPostFiling)
				set(rule, "operator", "like")
				set(def, "validations", append(f1hValidations(def), rule))
			},
			want: "unsupported operator",
		},
		{
			name: "history_average negative periods",
			mutate: func(_ *testing.T, def map[string]any) {
				rule := f4kHistoryRuleMap(ValidationTierPostFiling)
				set(rule, "periods", -1)
				set(def, "validations", append(f1hValidations(def), rule))
			},
			want: "negative periods",
		},
		{
			name: "history_average carries another kind field",
			mutate: func(_ *testing.T, def map[string]any) {
				rule := f4kHistoryRuleMap(ValidationTierPostFiling)
				set(rule, "right", "box_02_output_vat")
				set(def, "validations", append(f1hValidations(def), rule))
			},
			want: "fields for another kind",
		},
		{
			name: "compare carries periods",
			mutate: func(_ *testing.T, def map[string]any) {
				rule := f1hRule(ValidationKindCompare, ValidationTierBlocking,
					"periods_compare", "/fields/box_01_std_sales")
				set(rule, "left", "box_01_std_sales")
				set(rule, "operator", "gte")
				set(rule, "value", "0.00")
				set(rule, "periods", 2)
				set(def, "validations", append(f1hValidations(def), rule))
			},
			want: "fields for another kind",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := f1fLoad(t, func(_ map[string]any, defs map[string]map[string]any) {
				tc.mutate(t, defs[f1fVATFileOne])
			})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("load error = %v, want containing %q", err, tc.want)
			}
		})
	}
}
