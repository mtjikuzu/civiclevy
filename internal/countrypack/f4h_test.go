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
	rt, ok := pack.ReturnType("paye_monthly")
	if !ok {
		t.Fatal("reference pack has no paye_monthly return type")
	}
	wantRule := DueRule{Kind: DueRuleDayOfFollowingMonth, Day: 15}
	if rt.TaxType != TaxTypePAYE || !slices.Equal(rt.Cadences, []string{"monthly"}) ||
		rt.Opens != ReturnOpenPeriodEnd || rt.DueRule != wantRule || rt.BackPeriodGraceDays != 30 ||
		!slices.Equal(rt.DefinitionFiles, []string{f1fPayeFileOne}) {
		t.Fatalf("paye_monthly return type = %+v", rt)
	}
	def, ok := pack.ReturnDefinition("paye_monthly", "2026-12-01")
	if !ok {
		t.Fatal("reference pack has no paye_monthly definition")
	}
	if def.Version != 1 || def.Edition != "Simple PAYE 1" || def.EffectiveFrom != "2026-01-01" ||
		def.TaxDueField != "total_paye_declared" || len(def.Fields) != 2 {
		t.Fatalf("paye_monthly definition = %+v", def)
	}
	wantFields := []ReturnField{
		{ID: "total_remuneration", Type: FieldTypeMoney, Required: true},
		{ID: "total_paye_declared", Type: FieldTypeMoney, Required: true},
	}
	if !slices.EqualFunc(def.Fields, wantFields, func(a, b ReturnField) bool {
		return a.ID == b.ID && a.Type == b.Type && a.Required == b.Required && len(a.Choices) == 0
	}) {
		t.Fatalf("paye_monthly fields = %+v, want %+v", def.Fields, wantFields)
	}
	for _, field := range wantFields {
		if got := string(def.NilTemplate[field.ID]); got != `"0.00"` {
			t.Fatalf("nil template %s = %s, want \"0.00\"", field.ID, got)
		}
	}
	wantChannels := []string{ReturnChannelAPI, ReturnChannelPortal, ReturnChannelUpload, ReturnChannelBulk, ReturnChannelCounter}
	if !slices.Equal(def.Channels, wantChannels) {
		t.Fatalf("channels = %v, want %v", def.Channels, wantChannels)
	}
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
	if len(def.Validations) != 4 {
		t.Fatalf("paye_monthly validations = %+v, want 4", def.Validations)
	}
	total := def.Validations[0]
	if total.Kind != ValidationKindEqualsComputed || total.Tier != ValidationTierBlocking ||
		total.Reason != "total_mismatch" || total.Pointer != "/fields/total_paye_declared" ||
		total.Target != "total_paye_declared" || total.Tolerance != 0 {
		t.Fatalf("total validation = %+v", total)
	}
	negative := def.Validations[1]
	if negative.Kind != ValidationKindCompare || negative.Tier != ValidationTierBlocking ||
		negative.Reason != "negative_not_allowed" ||
		negative.Pointer != "/fields/total_paye_declared" ||
		negative.Left != "total_paye_declared" || negative.Operator != "gte" ||
		negative.Value != "0.00" {
		t.Fatalf("negative validation = %+v", negative)
	}
	remuneration := def.Validations[2]
	if remuneration.Kind != ValidationKindCompare || remuneration.Tier != ValidationTierBlocking ||
		remuneration.Reason != "remuneration_negative" ||
		remuneration.Pointer != "/fields/total_remuneration" ||
		remuneration.Left != "total_remuneration" || remuneration.Operator != "gte" ||
		remuneration.Value != "0.00" {
		t.Fatalf("remuneration validation = %+v", remuneration)
	}
	warning := def.Validations[3]
	if warning.Kind != ValidationKindGuard || warning.Tier != ValidationTierWarning ||
		warning.Reason != "paye_ratio_high" ||
		warning.Pointer != "/fields/total_paye_declared" ||
		warning.Name != "paye_ratio_high" ||
		warning.Expression != "total_paye_declared * 100 <= total_remuneration * 50" {
		t.Fatalf("paye warning validation = %+v", warning)
	}
	if warning.Compiled.Checked() == nil || warning.Compiled.Program() == nil {
		t.Fatal("paye guard validation did not retain compiled form")
	}
}
