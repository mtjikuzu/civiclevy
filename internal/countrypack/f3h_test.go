package countrypack

import (
	"slices"
	"strings"
	"testing"
)

const f3hIncomeSetting = "filing.returnTypes.income_annual"

func f3hIncomeComputation(def map[string]any) map[string]any {
	return arr(def, "computations")[0].(map[string]any)
}

func f3hIncomeBand(def map[string]any, index int) map[string]any {
	table := obj(obj(def, "bracketTables"), "income")
	row := arr(table, "rows")[0].(map[string]any)
	return arr(row, "bands")[index].(map[string]any)
}

func TestF3hReferencePackDefinesIncomeAnnualReturn(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	rt, ok := pack.ReturnType("income_annual")
	if !ok {
		t.Fatal("reference pack has no income_annual return type")
	}
	wantRule := DueRule{Kind: DueRuleMonthsAfterPeriodEnd, Months: 6, Day: 30}
	if rt.TaxType != TaxTypeIncome || !slices.Equal(rt.Cadences, []string{"annual"}) ||
		rt.Opens != ReturnOpenPeriodEnd || rt.DueRule != wantRule ||
		!slices.Equal(rt.DefinitionFiles, []string{f1fIncomeFileOne}) {
		t.Fatalf("income_annual return type = %+v", rt)
	}
	def, ok := pack.ReturnDefinition("income_annual", "2026-12-01")
	if !ok {
		t.Fatal("reference pack has no income_annual definition")
	}
	if def.Version != 1 || def.Edition != "Simple Income 1" || def.EffectiveFrom != "2026-01-01" ||
		def.TaxDueField != "box_02_tax_due" || len(def.Fields) != 2 {
		t.Fatalf("income_annual definition = %+v", def)
	}
	if def.Fields[0].ID != "box_01_taxable_income" || def.Fields[1].ID != "box_02_tax_due" ||
		!def.Fields[0].Required || !def.Fields[1].Required {
		t.Fatalf("income_annual fields = %+v", def.Fields)
	}
	if len(def.Computations) != 1 {
		t.Fatalf("income_annual computations = %+v", def.Computations)
	}
	comp := def.Computations[0]
	if comp.Target != "box_02_tax_due" || comp.Kind != FormulaKindBracket ||
		!slices.Equal(comp.Inputs, []string{"box_01_taxable_income"}) || comp.BracketTable != "income" {
		t.Fatalf("income bracket computation = %+v", comp)
	}
	table := def.BracketTables["income"]
	if len(table.Rows) != 1 || table.Rows[0].From != "2026-01-01" || table.Rows[0].Until != "" {
		t.Fatalf("income bracket table = %+v", table)
	}
	wantBands := []BracketBand{
		{UpTo: "50000.00", Rate: "0"},
		{UpTo: "150000.00", Rate: "18"},
		{Rate: "30"},
	}
	if !slices.Equal(table.Rows[0].Bands, wantBands) {
		t.Fatalf("income bands = %+v, want %+v", table.Rows[0].Bands, wantBands)
	}
}

func TestF3hLoaderRejectsInvalidBracketComputationsAndTables(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		vat     bool
		setting string
		reason  string
		mutate  func(def map[string]any)
	}{
		{name: "unknown bracket table", reason: "unknown bracket table", mutate: func(def map[string]any) {
			set(f3hIncomeComputation(def), "bracketTable", "missing")
		}},
		{name: "empty bracket table name", reason: "unknown bracket table", mutate: func(def map[string]any) {
			set(f3hIncomeComputation(def), "bracketTable", "")
		}},
		{name: "bracket target not money", reason: "wrong type", mutate: func(def map[string]any) {
			f1gAppendField(def, map[string]any{"id": "box_03_note", "type": FieldTypeText, "required": false})
			set(f3hIncomeComputation(def), "target", "box_03_note")
		}},
		{name: "bracket input not money", reason: "wrong type", mutate: func(def map[string]any) {
			f1gAppendField(def, map[string]any{"id": "box_03_note", "type": FieldTypeText, "required": false})
			set(f3hIncomeComputation(def), "inputs", []any{"box_03_note"})
		}},
		{name: "bracket without one input", reason: "needs one input", mutate: func(def map[string]any) {
			set(f3hIncomeComputation(def), "inputs", []any{})
		}},
		{name: "bracket carries rate table", reason: "bracket takes only", mutate: func(def map[string]any) {
			set(f3hIncomeComputation(def), "rateTable", "standard")
		}},
		{name: "bracket carries min", reason: "bracket takes only", mutate: func(def map[string]any) {
			set(f3hIncomeComputation(def), "min", "0.00")
		}},
		{name: "bracket table no rows", reason: "no rows", mutate: func(def map[string]any) {
			set(obj(def, "bracketTables")["income"].(map[string]any), "rows", []any{})
		}},
		{name: "bracket row invalid dates", reason: "dates", mutate: func(def map[string]any) {
			row := arr(obj(obj(def, "bracketTables"), "income"), "rows")[0].(map[string]any)
			set(row, "until", "2025-01-01")
		}},
		{name: "bracket row no bands", reason: "no bands", mutate: func(def map[string]any) {
			row := arr(obj(obj(def, "bracketTables"), "income"), "rows")[0].(map[string]any)
			set(row, "bands", []any{})
		}},
		{name: "bracket band invalid rate", reason: "invalid bracket rate", mutate: func(def map[string]any) {
			set(f3hIncomeBand(def, 0), "rate", "ten")
		}},
		{name: "bracket band non money bound", reason: "invalid bracket upper bound", mutate: func(def map[string]any) {
			set(f3hIncomeBand(def, 0), "upTo", "1.001")
		}},
		{name: "bracket band zero bound", reason: "invalid bracket upper bound", mutate: func(def map[string]any) {
			set(f3hIncomeBand(def, 0), "upTo", "0.00")
		}},
		{name: "bracket bands not increasing", reason: "invalid bracket upper bound", mutate: func(def map[string]any) {
			set(f3hIncomeBand(def, 1), "upTo", "50000.00")
		}},
		{name: "bracket open band before last", reason: "open bracket band must be last", mutate: func(def map[string]any) {
			delete(f3hIncomeBand(def, 0), "upTo")
		}},
		{name: "bracket last band bounded", reason: "last bracket band must be open-ended", mutate: func(def map[string]any) {
			set(f3hIncomeBand(def, 2), "upTo", "300000.00")
		}},
		{name: "multiply_rate carries bracket table", vat: true, reason: "multiply_rate takes no", mutate: func(def map[string]any) {
			set(f1gComputations(def)[0].(map[string]any), "bracketTable", "income")
		}},
		{name: "aggregate carries bracket table", vat: true, reason: "aggregate computation takes only inputs", mutate: func(def map[string]any) {
			set(f1gComputations(def)[1].(map[string]any), "bracketTable", "income")
		}},
		{name: "clamp carries bracket table", vat: true, reason: "clamp takes no", mutate: func(def map[string]any) {
			f1gAppendField(def, map[string]any{"id": "box_06_clamped", "type": FieldTypeMoney, "required": false})
			comp := f1gComputation("box_06_clamped", FormulaKindClamp, "box_05_net_tax_due")
			set(comp, "min", "0.00")
			set(comp, "bracketTable", "income")
			set(def, "computations", append(f1gComputations(def), comp))
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			setting := f3hIncomeSetting
			if tc.vat {
				setting = "filing.returnTypes.vat_monthly"
			}
			_, err := f1fLoad(t, func(_ map[string]any, defs map[string]map[string]any) {
				if tc.vat {
					tc.mutate(defs[f1fVATFileOne])
					return
				}
				tc.mutate(defs[f1fIncomeFileOne])
			})
			assertNamedFailure(t, err, setting, "")
			if !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("error %q does not contain %q", err, tc.reason)
			}
		})
	}
}
