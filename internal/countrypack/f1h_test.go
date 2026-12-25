package countrypack

import (
	"strings"
	"testing"
)

const f1hDefinitionsSetting = "filing.returnTypes.vat_monthly.definitions"

func f1hValidations(def map[string]any) []any {
	return arr(def, "validations")
}

func f1hRule(kind, tier, reason, pointer string) map[string]any {
	return map[string]any{"kind": kind, "tier": tier, "reason": reason, "pointer": pointer}
}

func TestF1hReferenceVATMonthlyLoadsValidations(t *testing.T) {
	t.Parallel()
	pack, err := LoadWithFS(packsFS, "packs/republic-of-example.json", testClock())
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	def, ok := pack.ReturnDefinition("vat_monthly", "2026-12-01")
	if !ok {
		t.Fatal("reference pack has no vat_monthly definition")
	}
	if len(def.Validations) != 2 {
		t.Fatalf("validations = %+v, want 2", def.Validations)
	}
	blocking := def.Validations[0]
	if blocking.Kind != ValidationKindEqualsComputed || blocking.Mode != ValidationModeAutoCorrect ||
		blocking.Tier != ValidationTierBlocking ||
		blocking.Reason != "total_mismatch" || blocking.Pointer != "/fields/box_05_net_tax_due" ||
		blocking.Target != "box_05_net_tax_due" || blocking.Tolerance != 100 {
		t.Fatalf("blocking validation = %+v", blocking)
	}
	warning := def.Validations[1]
	if warning.Kind != ValidationKindGuard || warning.Tier != ValidationTierWarning ||
		warning.Reason != "input_output_ratio_high" || warning.Pointer != "/fields/box_03_input_vat" ||
		warning.Name != "input_output_ratio_high" ||
		warning.Expression != "box_03_input_vat * 100 <= box_02_output_vat * 80" {
		t.Fatalf("warning validation = %+v", warning)
	}
	if warning.Compiled.Checked() == nil || warning.Compiled.Program() == nil {
		t.Fatal("guard validation did not retain compiled form")
	}
}

func TestF1hValidationChangeChangesPackChecksum(t *testing.T) {
	t.Parallel()
	base, err := f1fLoad(t, nil)
	if err != nil {
		t.Fatalf("load base pack: %v", err)
	}
	changed, err := f1fLoad(t, func(_ map[string]any, defs map[string]map[string]any) {
		warning := f1hValidations(defs[f1fVATFileOne])[1].(map[string]any)
		set(warning, "expression", "box_03_input_vat * 100 <= box_02_output_vat * 90")
	})
	if err != nil {
		t.Fatalf("load changed pack: %v", err)
	}
	if changed.Checksum() == base.Checksum() {
		t.Fatalf("checksum %s did not change when a validation changed", base.Checksum())
	}
}

func TestF1hLoaderRejectsInvalidValidationRulesNamingTheRule(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(t *testing.T, def map[string]any)
		want   []string
	}{
		{
			name: "missing reason",
			mutate: func(_ *testing.T, def map[string]any) {
				delete(f1hValidations(def)[0].(map[string]any), "reason")
			},
			want: []string{"missing reason"},
		},
		{
			name: "empty reason",
			mutate: func(_ *testing.T, def map[string]any) {
				set(f1hValidations(def)[0].(map[string]any), "reason", "")
			},
			want: []string{"missing reason"},
		},
		{
			name: "missing pointer",
			mutate: func(_ *testing.T, def map[string]any) {
				delete(f1hValidations(def)[0].(map[string]any), "pointer")
			},
			want: []string{"total_mismatch", "missing pointer"},
		},
		{
			name: "pointer without slash",
			mutate: func(_ *testing.T, def map[string]any) {
				set(f1hValidations(def)[0].(map[string]any), "pointer", "fields/box_05_net_tax_due")
			},
			want: []string{"total_mismatch", "missing pointer"},
		},
		{
			name: "repeated reason",
			mutate: func(t *testing.T, def map[string]any) {
				t.Helper()
				first := f1hValidations(def)[0].(map[string]any)
				set(def, "validations", append(f1hValidations(def), f1fCloneObject(t, first)))
			},
			want: []string{"total_mismatch", "repeats"},
		},
		{
			name: "unknown tier",
			mutate: func(_ *testing.T, def map[string]any) {
				set(f1hValidations(def)[0].(map[string]any), "tier", "advisory")
			},
			want: []string{"tier is unknown"},
		},
		{
			name: "unknown kind",
			mutate: func(_ *testing.T, def map[string]any) {
				set(f1hValidations(def)[0].(map[string]any), "kind", "regex")
			},
			want: []string{"total_mismatch", "unknown kind"},
		},
		{
			name: "guard compares money with decimal literal",
			mutate: func(_ *testing.T, def map[string]any) {
				set(f1hValidations(def)[1].(map[string]any), "expression", "box_03_input_vat > 0.05")
			},
			want: []string{"input_output_ratio_high", "decimal literal"},
		},
		{
			name: "guard names unknown field",
			mutate: func(_ *testing.T, def map[string]any) {
				set(f1hValidations(def)[1].(map[string]any), "expression", "missing_field > 0")
			},
			want: []string{"input_output_ratio_high"},
		},
		{
			name: "guard missing name",
			mutate: func(_ *testing.T, def map[string]any) {
				delete(f1hValidations(def)[1].(map[string]any), "name")
			},
			want: []string{"input_output_ratio_high", "needs name and expression"},
		},
		{
			name: "guard missing expression",
			mutate: func(_ *testing.T, def map[string]any) {
				delete(f1hValidations(def)[1].(map[string]any), "expression")
			},
			want: []string{"input_output_ratio_high", "needs name and expression"},
		},
		{
			name: "guard carries compare field",
			mutate: func(_ *testing.T, def map[string]any) {
				set(f1hValidations(def)[1].(map[string]any), "left", "box_03_input_vat")
			},
			want: []string{"input_output_ratio_high", "another kind"},
		},
		{
			name: "equals target not computed",
			mutate: func(_ *testing.T, def map[string]any) {
				set(f1hValidations(def)[0].(map[string]any), "target", "box_03_input_vat")
			},
			want: []string{"total_mismatch", "not a computed field"},
		},
		{
			name: "equals negative tolerance",
			mutate: func(_ *testing.T, def map[string]any) {
				set(f1hValidations(def)[0].(map[string]any), "tolerance", -1)
			},
			want: []string{"total_mismatch", "negative tolerance"},
		},
		{
			name: "equals carries compare field",
			mutate: func(_ *testing.T, def map[string]any) {
				set(f1hValidations(def)[0].(map[string]any), "left", "box_03_input_vat")
			},
			want: []string{"total_mismatch", "another kind"},
		},
		{
			name: "compare unknown left field",
			mutate: func(_ *testing.T, def map[string]any) {
				rule := f1hRule(ValidationKindCompare, ValidationTierBlocking, "rule_compare", "/fields/box_03_input_vat")
				set(rule, "left", "missing")
				set(rule, "operator", "gte")
				set(rule, "value", "0.00")
				set(def, "validations", []any{rule})
			},
			want: []string{"rule_compare", "unknown left field"},
		},
		{
			name: "compare both right operands",
			mutate: func(_ *testing.T, def map[string]any) {
				rule := f1hRule(ValidationKindCompare, ValidationTierBlocking, "rule_compare", "/fields/box_03_input_vat")
				set(rule, "left", "box_03_input_vat")
				set(rule, "operator", "gte")
				set(rule, "right", "box_04_import_vat")
				set(rule, "value", "0.00")
				set(def, "validations", []any{rule})
			},
			want: []string{"rule_compare", "exactly one right"},
		},
		{
			name: "compare unknown right field",
			mutate: func(_ *testing.T, def map[string]any) {
				rule := f1hRule(ValidationKindCompare, ValidationTierBlocking, "rule_compare", "/fields/box_03_input_vat")
				set(rule, "left", "box_03_input_vat")
				set(rule, "operator", "gte")
				set(rule, "right", "missing")
				set(def, "validations", []any{rule})
			},
			want: []string{"rule_compare", "unknown right field"},
		},
		{
			name: "compare invalid value",
			mutate: func(_ *testing.T, def map[string]any) {
				rule := f1hRule(ValidationKindCompare, ValidationTierBlocking, "rule_compare", "/fields/box_03_input_vat")
				set(rule, "left", "box_03_input_vat")
				set(rule, "operator", "gte")
				set(rule, "value", "bad")
				set(def, "validations", []any{rule})
			},
			want: []string{"rule_compare", "invalid value"},
		},
		{
			name: "compare unsupported operator",
			mutate: func(_ *testing.T, def map[string]any) {
				rule := f1hRule(ValidationKindCompare, ValidationTierBlocking, "rule_compare", "/fields/box_03_input_vat")
				set(rule, "left", "box_03_input_vat")
				set(rule, "operator", "like")
				set(rule, "value", "0.00")
				set(def, "validations", []any{rule})
			},
			want: []string{"rule_compare", "unsupported operator"},
		},
		{
			name: "compare carries equals field",
			mutate: func(_ *testing.T, def map[string]any) {
				rule := f1hRule(ValidationKindCompare, ValidationTierBlocking, "rule_compare", "/fields/box_03_input_vat")
				set(rule, "left", "box_03_input_vat")
				set(rule, "operator", "gte")
				set(rule, "value", "0.00")
				set(rule, "target", "box_05_net_tax_due")
				set(def, "validations", []any{rule})
			},
			want: []string{"rule_compare", "another kind"},
		},
		{
			name: "schedule sum unknown target",
			mutate: func(_ *testing.T, def map[string]any) {
				rule := f1hRule(ValidationKindScheduleSumEqual, ValidationTierBlocking, "rule_schedule", "/fields/box_05_net_tax_due")
				set(rule, "target", "missing")
				set(rule, "schedule", "employees")
				set(rule, "column", "withheld")
				set(def, "validations", []any{rule})
			},
			want: []string{"rule_schedule", "unknown target"},
		},
		{
			name: "schedule sum missing column",
			mutate: func(_ *testing.T, def map[string]any) {
				rule := f1hRule(ValidationKindScheduleSumEqual, ValidationTierBlocking, "rule_schedule", "/fields/box_05_net_tax_due")
				set(rule, "target", "box_05_net_tax_due")
				set(rule, "schedule", "employees")
				set(def, "validations", []any{rule})
			},
			want: []string{"rule_schedule", "needs schedule and column"},
		},
		{
			name: "schedule sum negative tolerance",
			mutate: func(_ *testing.T, def map[string]any) {
				rule := f1hRule(ValidationKindScheduleSumEqual, ValidationTierBlocking, "rule_schedule", "/fields/box_05_net_tax_due")
				set(rule, "target", "box_05_net_tax_due")
				set(rule, "schedule", "employees")
				set(rule, "column", "withheld")
				set(rule, "tolerance", -1)
				set(def, "validations", []any{rule})
			},
			want: []string{"rule_schedule", "negative tolerance"},
		},
		{
			name: "row compare missing left",
			mutate: func(_ *testing.T, def map[string]any) {
				rule := f1hRule(ValidationKindRowCompare, ValidationTierBlocking, "rule_row", "/schedules/employees/rows/{row}/withheld")
				set(rule, "schedule", "employees")
				set(rule, "operator", "lte")
				set(rule, "right", "gross")
				set(def, "validations", []any{rule})
			},
			want: []string{"rule_row", "needs schedule and left column"},
		},
		{
			name: "row compare no right operand",
			mutate: func(_ *testing.T, def map[string]any) {
				rule := f1hRule(ValidationKindRowCompare, ValidationTierBlocking, "rule_row", "/schedules/employees/rows/{row}/withheld")
				set(rule, "schedule", "employees")
				set(rule, "left", "withheld")
				set(rule, "operator", "lte")
				set(def, "validations", []any{rule})
			},
			want: []string{"rule_row", "needs exactly one right"},
		},
		{
			name: "row compare unsupported operator",
			mutate: func(_ *testing.T, def map[string]any) {
				rule := f1hRule(ValidationKindRowCompare, ValidationTierBlocking, "rule_row", "/schedules/employees/rows/{row}/withheld")
				set(rule, "schedule", "employees")
				set(rule, "left", "withheld")
				set(rule, "operator", "near")
				set(rule, "right", "gross")
				set(def, "validations", []any{rule})
			},
			want: []string{"rule_row", "unsupported operator"},
		},
		{
			name: "row compare carries target field",
			mutate: func(_ *testing.T, def map[string]any) {
				rule := f1hRule(ValidationKindRowCompare, ValidationTierBlocking, "rule_row", "/schedules/employees/rows/{row}/withheld")
				set(rule, "schedule", "employees")
				set(rule, "left", "withheld")
				set(rule, "operator", "lte")
				set(rule, "right", "gross")
				set(rule, "target", "box_05_net_tax_due")
				set(def, "validations", []any{rule})
			},
			want: []string{"rule_row", "another kind"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := f1fLoad(t, func(_ map[string]any, defs map[string]map[string]any) {
				tc.mutate(t, defs[f1fVATFileOne])
			})
			assertNamedFailure(t, err, f1hDefinitionsSetting, "")
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("error %q does not contain %q", err, want)
				}
			}
		})
	}
}

func f1hEmployeesSchedule() map[string]any {
	return map[string]any{
		"code": "employees", "rowKey": "id", "maxRows": 10, "required": true,
		"columns": []any{
			map[string]any{"id": "id", "type": FieldTypeText, "required": true},
			map[string]any{"id": "withheld", "type": FieldTypeMoney, "required": true},
			map[string]any{"id": "gross", "type": FieldTypeMoney, "required": true},
		},
	}
}

func TestF1hLoaderAcceptsEveryValidationKind(t *testing.T) {
	t.Parallel()
	pack, err := f1fLoad(t, func(_ map[string]any, defs map[string]map[string]any) {
		compare := f1hRule(ValidationKindCompare, ValidationTierBlocking, "negative_not_allowed", "/fields/box_03_input_vat")
		set(compare, "left", "box_03_input_vat")
		set(compare, "operator", "gte")
		set(compare, "value", "0.00")
		compareField := f1hRule(ValidationKindCompare, ValidationTierWarning, "output_cap", "/fields/box_02_output_vat")
		set(compareField, "left", "box_02_output_vat")
		set(compareField, "operator", "lte")
		set(compareField, "right", "box_05_net_tax_due")
		schedule := f1hRule(ValidationKindScheduleSumEqual, ValidationTierBlocking, "schedule_total_mismatch", "/fields/box_05_net_tax_due")
		set(schedule, "target", "box_05_net_tax_due")
		set(schedule, "schedule", "employees")
		set(schedule, "column", "withheld")
		set(schedule, "tolerance", 100)
		row := f1hRule(ValidationKindRowCompare, ValidationTierPostFiling, "row_arithmetic", "/schedules/employees/rows/{row}/withheld")
		set(row, "visibility", ValidationVisibilityOfficer)
		set(row, "schedule", "employees")
		set(row, "left", "withheld")
		set(row, "operator", "lte")
		set(row, "right", "gross")
		tinRule := f1hRule(ValidationKindTINFormat, ValidationTierBlocking, "tin_format",
			"/schedules/employees/rows/{row}/id")
		set(tinRule, "schedule", "employees")
		set(tinRule, "column", "id")
		set(defs[f1fVATFileOne], "schedules", []any{f1hEmployeesSchedule()})
		set(defs[f1fVATFileOne], "validations", append(f1hValidations(defs[f1fVATFileOne]), compare, compareField, schedule, row, tinRule))
	})
	if err != nil {
		t.Fatalf("load every validation kind: %v", err)
	}
	def, ok := pack.ReturnDefinition("vat_monthly", "2026-12-01")
	if !ok || len(def.Validations) != 7 {
		t.Fatalf("validations = %+v, %v; want 7", def.Validations, ok)
	}
}

func TestF1hCompareLoaderCoversEveryTypedValue(t *testing.T) {
	t.Parallel()
	valid := []struct {
		left  string
		value string
	}{
		{left: "amount", value: "-1.00"},
		{left: "count", value: "-1"},
		{left: "tax_rate", value: "20"},
		{left: "day", value: "2026-01-01"},
		{left: "note", value: "text"},
		{left: "status", value: "a"},
		{left: "flag", value: "true"},
	}
	rules := make([]any, 0, len(valid))
	for i, item := range valid {
		rule := f1hRule(ValidationKindCompare, ValidationTierBlocking, "compare_"+item.left, "/fields/"+item.left)
		set(rule, "left", item.left)
		set(rule, "operator", "ne")
		set(rule, "value", item.value)
		rules = append(rules, rule)
		if i == 0 {
			// Keep one ordering operator on a non-boolean field covered.
			set(rule, "operator", "gte")
		}
	}
	if _, err := f1fLoadAllTypes(t, func(def map[string]any) {
		set(def, "validations", rules)
	}); err != nil {
		t.Fatalf("load typed compare rules: %v", err)
	}
	for _, tc := range []struct {
		name  string
		left  string
		value string
	}{
		{name: "money", left: "amount", value: "bad"},
		{name: "whole number", left: "count", value: "bad"},
		{name: "rate", left: "tax_rate", value: "bad"},
		{name: "date", left: "day", value: "bad"},
		{name: "boolean", left: "flag", value: "yes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := f1fLoadAllTypes(t, func(def map[string]any) {
				rule := f1hRule(ValidationKindCompare, ValidationTierBlocking, "compare_bad", "/fields/"+tc.left)
				set(rule, "left", tc.left)
				set(rule, "operator", "eq")
				set(rule, "value", tc.value)
				set(def, "validations", []any{rule})
			})
			assertNamedFailure(t, err, f1hDefinitionsSetting, "")
			if !strings.Contains(err.Error(), "invalid value") {
				t.Fatalf("error %q does not contain invalid value", err)
			}
		})
	}
}

func TestF1hCompareLoaderRejectsDifferentTypesAndBooleanOrdering(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		left  string
		op    string
		right string
		value string
		want  string
	}{
		{name: "different field types", left: "amount", op: "eq", right: "count", want: "different field types"},
		{name: "boolean ordering", left: "flag", op: "gt", value: "true", want: "unsupported operator"},
		{name: "boolean only eq", left: "flag", op: "eq", value: "true"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := f1fLoadAllTypes(t, func(def map[string]any) {
				rule := f1hRule(ValidationKindCompare, ValidationTierBlocking, "compare_rule", "/fields/"+tc.left)
				set(rule, "left", tc.left)
				set(rule, "operator", tc.op)
				if tc.right != "" {
					set(rule, "right", tc.right)
				} else {
					set(rule, "value", tc.value)
				}
				set(def, "validations", []any{rule})
			})
			if tc.want == "" {
				if err != nil {
					t.Fatalf("load valid compare: %v", err)
				}
				return
			}
			assertNamedFailure(t, err, f1hDefinitionsSetting, "")
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not contain %q", err, tc.want)
			}
		})
	}
}

func TestF1hScheduleSumWholeToleranceIsRejected(t *testing.T) {
	t.Parallel()
	_, err := f1fLoadAllTypes(t, func(def map[string]any) {
		rule := f1hRule(ValidationKindScheduleSumEqual, ValidationTierBlocking, "schedule_whole", "/fields/count")
		set(rule, "target", "count")
		set(rule, "schedule", "rows")
		set(rule, "column", "n")
		set(rule, "tolerance", 1)
		set(def, "validations", []any{rule})
	})
	assertNamedFailure(t, err, f1hDefinitionsSetting, "")
	if !strings.Contains(err.Error(), "tolerance applies to money only") {
		t.Fatalf("error %q does not mention money-only tolerance", err)
	}
}
