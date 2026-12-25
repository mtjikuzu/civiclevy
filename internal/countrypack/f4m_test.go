package countrypack

import (
	"slices"
	"strings"
	"testing"
)

func f4mReconciliationRuleMap(tier string) map[string]any {
	rule := f1hRule(ValidationKindMonthlyReconciliation, tier, "paye_annual_mismatch",
		"/fields/total_paye_declared")
	set(rule, "target", "total_paye_declared")
	set(rule, "sourceReturnType", "paye_monthly")
	set(rule, "sourceField", "total_paye_declared")
	set(rule, "visibility", ValidationVisibilityTaxpayer)
	return rule
}

func TestF4mReferencePackDefinesPayeAnnualReturn(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	rt, ok := pack.ReturnType("paye_annual")
	if !ok {
		t.Fatal("reference pack has no paye_annual return type")
	}
	wantRule := DueRule{Kind: DueRuleMonthsAfterPeriodEnd, Months: 6, Day: 30}
	if rt.TaxType != TaxTypePAYE || !slices.Equal(rt.Cadences, []string{"annual"}) ||
		rt.Opens != ReturnOpenPeriodEnd || rt.DueRule != wantRule ||
		rt.BackPeriodGraceDays != 30 || rt.CaptureMode != CaptureModeSingle ||
		!slices.Equal(rt.DefinitionFiles, []string{f1fPayeAnnualFile}) {
		t.Fatalf("paye_annual return type = %+v", rt)
	}
	def, ok := pack.ReturnDefinition("paye_annual", "2026-12-01")
	if !ok {
		t.Fatal("reference pack has no paye_annual definition")
	}
	f4mAssertAnnualHeader(t, def)
	f4mAssertAnnualFields(t, def)
	f4mAssertAnnualRules(t, def)
}

func f4mAssertAnnualHeader(t *testing.T, def ReturnDefinition) {
	t.Helper()
	if def.Version != 1 || def.Edition != "Simple PAYE 1" ||
		def.EffectiveFrom != "2026-01-01" || def.TaxDueField != "total_paye_declared" ||
		len(def.Schedules) != 0 || len(def.Computations) != 0 {
		t.Fatalf("paye_annual definition = %+v", def)
	}
	wantChannels := []string{ReturnChannelAPI, ReturnChannelPortal, ReturnChannelUpload,
		ReturnChannelBulk, ReturnChannelCounter}
	if !slices.Equal(def.Channels, wantChannels) {
		t.Fatalf("paye_annual channels = %v, want %v", def.Channels, wantChannels)
	}
}

func f4mAssertAnnualFields(t *testing.T, def ReturnDefinition) {
	t.Helper()
	wantFields := []ReturnField{
		{ID: "total_remuneration", Type: FieldTypeMoney, Required: true},
		{ID: "total_paye_declared", Type: FieldTypeMoney, Required: true},
	}
	if !slices.EqualFunc(def.Fields, wantFields, func(a, b ReturnField) bool {
		return a.ID == b.ID && a.Type == b.Type && a.Required == b.Required &&
			len(a.Choices) == 0
	}) {
		t.Fatalf("paye_annual fields = %+v, want %+v", def.Fields, wantFields)
	}
	for _, field := range wantFields {
		if got := string(def.NilTemplate[field.ID]); got != `"0.00"` {
			t.Fatalf("paye_annual nil template %s = %s, want \"0.00\"", field.ID, got)
		}
	}
}

func f4mAssertAnnualRules(t *testing.T, def ReturnDefinition) {
	t.Helper()
	if len(def.Validations) != 3 {
		t.Fatalf("paye_annual validations = %+v, want 3", def.Validations)
	}
	f4mAssertNegativeRule(t, def.Validations[0], "negative_not_allowed",
		"/fields/total_paye_declared", "total_paye_declared")
	f4mAssertNegativeRule(t, def.Validations[1], "remuneration_negative",
		"/fields/total_remuneration", "total_remuneration")
	f4mAssertReconciliationRule(t, def.Validations[2], "paye_annual_mismatch",
		"/fields/total_paye_declared", "total_paye_declared", "total_paye_declared")
}

func f4mAssertReconciliationRule(t *testing.T, rule ValidationRule, reason, pointer,
	target, sourceField string,
) {
	t.Helper()
	if rule.Kind != ValidationKindMonthlyReconciliation || rule.Tier != ValidationTierPostFiling ||
		rule.Reason != reason || rule.Pointer != pointer || rule.Target != target ||
		rule.SourceReturnType != "paye_monthly" || rule.SourceField != sourceField ||
		rule.Visibility != ValidationVisibilityTaxpayer {
		t.Fatalf("monthly reconciliation rule = %+v", rule)
	}
}

func f4mAssertNegativeRule(t *testing.T, rule ValidationRule, reason, pointer, field string) {
	t.Helper()
	if rule.Kind != ValidationKindCompare || rule.Tier != ValidationTierBlocking ||
		rule.Reason != reason || rule.Pointer != pointer || rule.Left != field ||
		rule.Operator != "gte" || rule.Value != "0.00" {
		t.Fatalf("%s validation = %+v", reason, rule)
	}
}

func TestF4mLoaderRejectsInvalidMonthlyReconciliationRules(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(pack map[string]any, defs map[string]map[string]any)
		want   string
	}{
		{"requires post-filing tier", func(_ map[string]any, defs map[string]map[string]any) {
			rule := f4mReconciliationRuleMap(ValidationTierBlocking)
			delete(rule, "visibility")
			set(defs[f1fPayeAnnualFile], "validations", []any{rule})
		}, "requires post-filing tier"},
		{"missing target", func(_ map[string]any, defs map[string]map[string]any) {
			rule := f4mReconciliationRuleMap(ValidationTierPostFiling)
			delete(rule, "target")
			set(defs[f1fPayeAnnualFile], "validations", []any{rule})
		}, "names unknown target field"},
		{"unknown target", func(_ map[string]any, defs map[string]map[string]any) {
			rule := f4mReconciliationRuleMap(ValidationTierPostFiling)
			set(rule, "target", "missing")
			set(defs[f1fPayeAnnualFile], "validations", []any{rule})
		}, "names unknown target field"},
		{"non-money target", func(_ map[string]any, defs map[string]map[string]any) {
			def := defs[f1fPayeAnnualFile]
			set(def, "fields", append(arr(def, "fields"), map[string]any{
				"id": "note", "type": FieldTypeText, "required": false,
			}))
			rule := f4mReconciliationRuleMap(ValidationTierPostFiling)
			set(rule, "target", "note")
			set(def, "validations", []any{rule})
		}, "target field must be money"},
		{"missing source return type", func(_ map[string]any, defs map[string]map[string]any) {
			rule := f4mReconciliationRuleMap(ValidationTierPostFiling)
			delete(rule, "sourceReturnType")
			set(defs[f1fPayeAnnualFile], "validations", []any{rule})
		}, "needs sourceReturnType and sourceField"},
		{"missing source field", func(_ map[string]any, defs map[string]map[string]any) {
			rule := f4mReconciliationRuleMap(ValidationTierPostFiling)
			delete(rule, "sourceField")
			set(defs[f1fPayeAnnualFile], "validations", []any{rule})
		}, "needs sourceReturnType and sourceField"},
		{"unknown source return type", func(_ map[string]any, defs map[string]map[string]any) {
			rule := f4mReconciliationRuleMap(ValidationTierPostFiling)
			set(rule, "sourceReturnType", "missing")
			set(defs[f1fPayeAnnualFile], "validations", []any{rule})
		}, "names unknown source return type"},
		{"unknown source field", func(_ map[string]any, defs map[string]map[string]any) {
			rule := f4mReconciliationRuleMap(ValidationTierPostFiling)
			set(rule, "sourceField", "missing")
			set(defs[f1fPayeAnnualFile], "validations", []any{rule})
		}, "names unknown or non-money source field"},
		{"non-money source field", func(_ map[string]any, defs map[string]map[string]any) {
			monthly := defs[f1fPayeFileOne]
			set(monthly, "fields", append(arr(monthly, "fields"), map[string]any{
				"id": "note", "type": FieldTypeText, "required": false,
			}))
			rule := f4mReconciliationRuleMap(ValidationTierPostFiling)
			set(rule, "sourceField", "note")
			set(defs[f1fPayeAnnualFile], "validations", []any{rule})
		}, "names unknown or non-money source field"},
		{"another kind field", func(_ map[string]any, defs map[string]map[string]any) {
			rule := f4mReconciliationRuleMap(ValidationTierPostFiling)
			set(rule, "left", "total_paye_declared")
			set(defs[f1fPayeAnnualFile], "validations", []any{rule})
		}, "fields for another kind"},
		{"compare carries source fields", func(_ map[string]any, defs map[string]map[string]any) {
			rule := f1hRule(ValidationKindCompare, ValidationTierBlocking, "compare_rule",
				"/fields/total_paye_declared")
			set(rule, "left", "total_paye_declared")
			set(rule, "operator", "gte")
			set(rule, "value", "0.00")
			set(rule, "sourceReturnType", "paye_monthly")
			set(rule, "sourceField", "total_paye_declared")
			set(defs[f1fPayeAnnualFile], "validations", []any{rule})
		}, "fields for another kind"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := f1fLoad(t, tc.mutate)
			assertNamedFailure(t, err, "filing.returnTypes.paye_annual.definitions", "")
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not contain %q", err, tc.want)
			}
		})
	}
}
