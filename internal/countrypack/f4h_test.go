package countrypack

import (
	"slices"
	"testing"
)

func TestF4hReferencePackDefinesPayeMonthlyReturn(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	assertF4hPayeReturnType(t, pack)
	def := f4hPayeDefinition(t, pack)
	assertF4hPayeHeader(t, def)
	assertF4hPayeFields(t, def)
	assertF4hPayeComputation(t, def)
	assertF4hPayeValidations(t, def)
}

func assertF4hPayeReturnType(t *testing.T, pack *Pack) {
	t.Helper()
	rt, ok := pack.ReturnType("paye_monthly")
	if !ok {
		t.Fatal("reference pack has no paye_monthly return type")
	}
	wantRule := DueRule{Kind: DueRuleDayOfFollowingMonth, Day: 15}
	if rt.TaxType != TaxTypePAYE || !slices.Equal(rt.Cadences, []string{"monthly"}) {
		t.Fatalf("paye_monthly return type = %+v", rt)
	}
	if rt.Opens != ReturnOpenPeriodEnd || rt.DueRule != wantRule || rt.BackPeriodGraceDays != 30 ||
		!slices.Equal(rt.DefinitionFiles, []string{f1fPayeFileOne}) {
		t.Fatalf("paye_monthly return type = %+v", rt)
	}
}

func f4hPayeDefinition(t *testing.T, pack *Pack) ReturnDefinition {
	t.Helper()
	def, ok := pack.ReturnDefinition("paye_monthly", "2026-12-01")
	if !ok {
		t.Fatal("reference pack has no paye_monthly definition")
	}
	return def
}

func assertF4hPayeHeader(t *testing.T, def ReturnDefinition) {
	t.Helper()
	if def.Version != 1 || def.Edition != "Simple PAYE 1" || def.EffectiveFrom != "2026-01-01" ||
		def.TaxDueField != "total_paye_declared" || len(def.Fields) != 2 {
		t.Fatalf("paye_monthly definition = %+v", def)
	}
}

func assertF4hPayeFields(t *testing.T, def ReturnDefinition) {
	t.Helper()
	wantFields := []ReturnField{
		{ID: "total_remuneration", Type: FieldTypeMoney, Required: true},
		{ID: "total_paye_declared", Type: FieldTypeMoney, Required: true},
	}
	if !slices.EqualFunc(def.Fields, wantFields, func(a, b ReturnField) bool {
		return a.ID == b.ID && a.Type == b.Type && a.Required == b.Required && len(a.Choices) == 0
	}) {
		t.Fatalf("paye_monthly fields = %+v, want %+v", def.Fields, wantFields)
	}
	assertF4hPayeNilTemplate(t, def, wantFields)
	wantChannels := []string{ReturnChannelAPI, ReturnChannelPortal, ReturnChannelUpload, ReturnChannelBulk, ReturnChannelCounter}
	if !slices.Equal(def.Channels, wantChannels) {
		t.Fatalf("channels = %v, want %v", def.Channels, wantChannels)
	}
}

func assertF4hPayeNilTemplate(t *testing.T, def ReturnDefinition, fields []ReturnField) {
	t.Helper()
	for _, field := range fields {
		if got := string(def.NilTemplate[field.ID]); got != `"0.00"` {
			t.Fatalf("nil template %s = %s, want \"0.00\"", field.ID, got)
		}
	}
}

func assertF4hPayeComputation(t *testing.T, def ReturnDefinition) {
	t.Helper()
	if len(def.Computations) != 1 {
		t.Fatalf("paye_monthly computations = %+v", def.Computations)
	}
	comp := def.Computations[0]
	if comp.Target != "total_paye_declared" || comp.Kind != FormulaKindMultiplyRate ||
		!slices.Equal(comp.Inputs, []string{"total_remuneration"}) || comp.RateTable != "withholding" {
		t.Fatalf("paye_monthly computation = %+v", comp)
	}
	table := def.RateTables["withholding"]
	if len(table.Rows) != 1 || table.Rows[0].From != "2026-01-01" || table.Rows[0].Until != "" ||
		table.Rows[0].Rate != "10" {
		t.Fatalf("withholding rate table = %+v", table)
	}
}

func assertF4hPayeValidations(t *testing.T, def ReturnDefinition) {
	t.Helper()
	if len(def.Validations) != 7 {
		t.Fatalf("paye_monthly validations = %+v, want 7", def.Validations)
	}
	assertF4hPayeTotalValidation(t, def.Validations[0])
	assertF4hPayeCompareValidation(t, def.Validations[1], "negative_not_allowed",
		"/fields/total_paye_declared", "total_paye_declared")
	assertF4hPayeCompareValidation(t, def.Validations[2], "remuneration_negative",
		"/fields/total_remuneration", "total_remuneration")
	assertF4hPayeWarningValidation(t, def.Validations[3])
	assertF4hPayeTINValidation(t, def.Validations[6])
}

func assertF4hPayeTINValidation(t *testing.T, rule ValidationRule) {
	t.Helper()
	if rule.Kind != ValidationKindTINFormat || rule.Tier != ValidationTierBlocking ||
		rule.Reason != "tin_format" ||
		rule.Pointer != "/schedules/paye_emp_list/rows/{row}/employee_tin" ||
		rule.Schedule != "paye_emp_list" || rule.Column != "employee_tin" {
		t.Fatalf("paye TIN validation = %+v", rule)
	}
}

func assertF4hPayeTotalValidation(t *testing.T, rule ValidationRule) {
	t.Helper()
	if rule.Kind != ValidationKindEqualsComputed || rule.Tier != ValidationTierBlocking ||
		rule.Reason != "total_mismatch" || rule.Pointer != "/fields/total_paye_declared" ||
		rule.Target != "total_paye_declared" || rule.Tolerance != 0 {
		t.Fatalf("total validation = %+v", rule)
	}
}

func assertF4hPayeCompareValidation(t *testing.T, rule ValidationRule,
	reason, pointer, field string,
) {
	t.Helper()
	if rule.Kind != ValidationKindCompare || rule.Tier != ValidationTierBlocking ||
		rule.Reason != reason || rule.Pointer != pointer || rule.Left != field ||
		rule.Operator != "gte" || rule.Value != "0.00" {
		t.Fatalf("%s validation = %+v", reason, rule)
	}
}

func assertF4hPayeWarningValidation(t *testing.T, rule ValidationRule) {
	t.Helper()
	if rule.Kind != ValidationKindGuard || rule.Tier != ValidationTierWarning ||
		rule.Reason != "paye_ratio_high" || rule.Pointer != "/fields/total_paye_declared" ||
		rule.Name != "paye_ratio_high" ||
		rule.Expression != "total_paye_declared * 100 <= total_remuneration * 50" {
		t.Fatalf("paye warning validation = %+v", rule)
	}
	if rule.Compiled.Checked() == nil || rule.Compiled.Program() == nil {
		t.Fatal("paye guard validation did not retain compiled form")
	}
}
