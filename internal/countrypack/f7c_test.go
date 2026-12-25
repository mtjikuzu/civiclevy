package countrypack

import (
	"slices"
	"testing"
)

const f7cAuditedStatements = "AUDITED_STATEMENTS"

func TestF7cReferenceIncomeAnnualListsAuditedStatements(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	def, ok := pack.ReturnDefinition("income_annual", "2026-12-01")
	if !ok {
		t.Fatal("reference pack has no income_annual definition")
	}
	if len(def.Attachments) != 1 || def.Attachments[0] != f7cAuditedStatements {
		t.Fatalf("income_annual attachments = %v, want [%s]",
			def.Attachments, f7cAuditedStatements)
	}
	vat, ok := pack.ReturnDefinition("vat_monthly", "2026-12-01")
	if !ok || len(vat.Attachments) != 0 {
		t.Fatalf("vat_monthly attachments = %v (found=%v), want none", vat.Attachments, ok)
	}
}

func TestF7cLoaderReadsAttachmentCodes(t *testing.T) {
	t.Parallel()
	loaded, err := f1fLoad(t, func(_ map[string]any, definitions map[string]map[string]any) {
		set(definitions[f1fVATFileOne], "attachments", []any{
			f7cAuditedStatements,
			map[string]any{"code": "SUPPORTING_NOTE"},
			map[string]any{"code": "OPTIONAL_NOTE", "required": false},
		})
	})
	if err != nil {
		t.Fatalf("load pack with attachments: %v", err)
	}
	def, ok := loaded.ReturnDefinition("vat_monthly", "2026-12-01")
	if !ok {
		t.Fatal("loaded pack has no vat_monthly definition")
	}
	want := AttachmentCodes{f7cAuditedStatements, "SUPPORTING_NOTE"}
	if !slices.Equal(def.Attachments, want) {
		t.Fatalf("attachments = %v, want %v", def.Attachments, want)
	}
}

func TestF7cLoaderRejectsBadAttachmentChecklists(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		setting string
		value   any
	}{
		{"blank code", "filing.returnTypes.vat_monthly.definitions", []any{""}},
		{"whitespace code", "filing.returnTypes.vat_monthly.definitions", []any{" AUDITED"}},
		{"duplicate code", "filing.returnTypes.vat_monthly.definitions",
			[]any{f7cAuditedStatements, f7cAuditedStatements}},
		{"slash in code", "filing.returnTypes.vat_monthly.definitions", []any{"AUDITED/STATEMENTS"}},
		{"wrong type", "filing.returnTypes.vat_monthly.definitionFiles", "AUDITED_STATEMENTS"},
		{"object without code", "filing.returnTypes.vat_monthly.definitionFiles",
			[]any{map[string]any{"required": true}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := f1fLoad(t, func(_ map[string]any, definitions map[string]map[string]any) {
				set(definitions[f1fVATFileOne], "attachments", tc.value)
			})
			assertNamedFailure(t, err, tc.setting, "")
		})
	}
}
