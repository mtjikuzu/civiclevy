package countrypack

import (
	"strings"
	"testing"
)

func f4lTINRuleMap(tier string) map[string]any {
	rule := f1hRule(ValidationKindTINFormat, tier, "tin_format",
		"/schedules/employees/rows/{row}/id")
	set(rule, "schedule", "employees")
	set(rule, "column", "id")
	return rule
}

func TestF4lLoaderAcceptsTINFormatRowRule(t *testing.T) {
	t.Parallel()
	pack, err := f1fLoad(t, func(_ map[string]any, defs map[string]map[string]any) {
		def := defs[f1fVATFileOne]
		set(def, "schedules", []any{f1hEmployeesSchedule()})
		set(def, "validations", append(f1hValidations(def), f4lTINRuleMap(ValidationTierBlocking)))
	})
	if err != nil {
		t.Fatalf("load tin_format rule: %v", err)
	}
	def, ok := pack.ReturnDefinition("vat_monthly", "2026-12-01")
	if !ok || len(def.Validations) != 3 {
		t.Fatalf("validations = %+v, %v; want 3", def.Validations, ok)
	}
	rule := def.Validations[2]
	if rule.Kind != ValidationKindTINFormat || rule.Tier != ValidationTierBlocking ||
		rule.Reason != "tin_format" ||
		rule.Pointer != "/schedules/employees/rows/{row}/id" ||
		rule.Schedule != "employees" || rule.Column != "id" {
		t.Fatalf("tin_format rule = %+v", rule)
	}
}

func TestF4lLoaderRejectsInvalidTINFormatRules(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(def map[string]any, rule map[string]any)
		want   string
	}{
		{"warning tier", func(_ map[string]any, rule map[string]any) {
			set(rule, "tier", ValidationTierWarning)
		}, "tin_format requires blocking tier"},
		{"missing schedule", func(_ map[string]any, rule map[string]any) {
			set(rule, "schedule", "")
		}, "needs schedule and column"},
		{"missing column", func(_ map[string]any, rule map[string]any) {
			set(rule, "column", "")
		}, "needs schedule and column"},
		{"unknown schedule", func(_ map[string]any, rule map[string]any) {
			set(rule, "schedule", "missing")
		}, "names unknown schedule"},
		{"unknown column", func(_ map[string]any, rule map[string]any) {
			set(rule, "column", "missing")
		}, "names unknown column"},
		{"non-text column", func(_ map[string]any, rule map[string]any) {
			set(rule, "column", "withheld")
		}, "column must be text"},
		{"carries target", func(_ map[string]any, rule map[string]any) {
			set(rule, "target", "box_05_net_tax_due")
		}, "has fields for another kind"},
		{"carries tolerance", func(_ map[string]any, rule map[string]any) {
			set(rule, "tolerance", 1)
		}, "has fields for another kind"},
		{"carries operator", func(_ map[string]any, rule map[string]any) {
			set(rule, "operator", "eq")
		}, "has fields for another kind"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := f1fLoad(t, func(_ map[string]any, defs map[string]map[string]any) {
				def := defs[f1fVATFileOne]
				set(def, "schedules", []any{f1hEmployeesSchedule()})
				rule := f4lTINRuleMap(ValidationTierBlocking)
				tc.mutate(def, rule)
				set(def, "validations", append(f1hValidations(def), rule))
			})
			if err == nil || !strings.Contains(err.Error(), "tin_format") ||
				!strings.Contains(err.Error(), tc.want) {
				t.Fatalf("load error = %v, want tin_format containing %q", err, tc.want)
			}
		})
	}
}
