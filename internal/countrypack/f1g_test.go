package countrypack

import (
	"strings"
	"testing"
)

const f1gDefinitionSetting = "filing.returnTypes.vat_monthly"

func f1gComputations(def map[string]any) []any {
	return arr(def, "computations")
}

func f1gAppendField(def map[string]any, field map[string]any) {
	set(def, "fields", append(arr(def, "fields"), field))
}

func f1gComputation(target, kind string, inputs ...string) map[string]any {
	rawInputs := make([]any, 0, len(inputs))
	for _, input := range inputs {
		rawInputs = append(rawInputs, input)
	}
	return map[string]any{"target": target, "kind": kind, "inputs": rawInputs}
}

func TestF1gReferenceVATMonthlyLoadsComputations(t *testing.T) {
	t.Parallel()
	pack, err := LoadWithFS(packsFS, "packs/republic-of-example.json", testClock())
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	def, ok := pack.ReturnDefinition("vat_monthly", "2026-12-01")
	if !ok {
		t.Fatal("reference pack has no vat_monthly definition")
	}
	if len(def.Computations) != 2 {
		t.Fatalf("computations = %+v, want 2", def.Computations)
	}
	outputTax := def.Computations[0]
	if outputTax.Target != "box_02_output_vat" || outputTax.Kind != FormulaKindMultiplyRate ||
		len(outputTax.Inputs) != 1 || outputTax.Inputs[0] != "box_01_std_sales" || outputTax.RateTable != "standard" {
		t.Fatalf("output tax computation = %+v", outputTax)
	}
	netTax := def.Computations[1]
	if netTax.Target != "box_05_net_tax_due" || netTax.Kind != FormulaKindSubtract ||
		len(netTax.Inputs) != 3 || netTax.Inputs[0] != "box_02_output_vat" ||
		netTax.Inputs[1] != "box_03_input_vat" || netTax.Inputs[2] != "box_04_import_vat" {
		t.Fatalf("net tax computation = %+v", netTax)
	}
}

func TestF1gLoaderAcceptsClampComputation(t *testing.T) {
	t.Parallel()
	pack, err := f1fLoad(t, func(_ map[string]any, defs map[string]map[string]any) {
		def := defs[f1fVATFileOne]
		f1gAppendField(def, map[string]any{"id": "box_06_clamped", "type": FieldTypeMoney, "required": false})
		clamp := f1gComputation("box_06_clamped", FormulaKindClamp, "box_05_net_tax_due")
		set(clamp, "min", "0.00")
		set(clamp, "max", "50000.00")
		set(def, "computations", append(f1gComputations(def), clamp))
	})
	if err != nil {
		t.Fatalf("load clamp definition: %v", err)
	}
	def, ok := pack.ReturnDefinition("vat_monthly", "2026-12-01")
	if !ok || len(def.Computations) != 3 || def.Computations[2].Kind != FormulaKindClamp {
		t.Fatalf("clamp definition = %+v, %v", def, ok)
	}
}

func TestF1gComputationChangeChangesPackChecksum(t *testing.T) {
	t.Parallel()
	base, err := f1fLoad(t, nil)
	if err != nil {
		t.Fatalf("load base pack: %v", err)
	}
	changed, err := f1fLoad(t, func(_ map[string]any, defs map[string]map[string]any) {
		set(f1gComputations(defs[f1fVATFileOne])[0].(map[string]any), "inputs", []any{"box_03_input_vat"})
	})
	if err != nil {
		t.Fatalf("load changed pack: %v", err)
	}
	if changed.Checksum() == base.Checksum() {
		t.Fatalf("checksum %s did not change when a computation changed", base.Checksum())
	}
}

func TestF1gLoaderRejectsInvalidComputations(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		reason string
		mutate func(def map[string]any)
	}{
		{
			name:   "cycle between two targets",
			reason: "cycle",
			mutate: func(def map[string]any) {
				set(def, "computations", []any{
					f1gComputation("box_02_output_vat", FormulaKindSum, "box_05_net_tax_due"),
					f1gComputation("box_05_net_tax_due", FormulaKindSum, "box_02_output_vat"),
				})
			},
		},
		{
			name:   "self cycle",
			reason: "cycle",
			mutate: func(def map[string]any) {
				set(def, "computations", []any{
					f1gComputation("box_02_output_vat", FormulaKindSum, "box_02_output_vat"),
				})
			},
		},
		{
			name:   "unknown target field",
			reason: "unknown field",
			mutate: func(def map[string]any) {
				set(f1gComputations(def)[0].(map[string]any), "target", "box_99_missing")
			},
		},
		{
			name:   "unknown input field",
			reason: "unknown field",
			mutate: func(def map[string]any) {
				set(f1gComputations(def)[0].(map[string]any), "inputs", []any{"box_99_missing"})
			},
		},
		{
			name:   "unknown kind including bracket",
			reason: "unknown computation kind",
			mutate: func(def map[string]any) {
				set(f1gComputations(def)[0].(map[string]any), "kind", "bracket")
			},
		},
		{
			name:   "duplicate target",
			reason: "duplicate computation target",
			mutate: func(def map[string]any) {
				comps := f1gComputations(def)
				set(def, "computations", append(comps, f1gComputation("box_02_output_vat", FormulaKindSum, "box_01_std_sales")))
			},
		},
		{
			name:   "duplicate input",
			reason: "duplicate computation input",
			mutate: func(def map[string]any) {
				set(f1gComputations(def)[1].(map[string]any), "inputs", []any{"box_02_output_vat", "box_02_output_vat"})
			},
		},
		{
			name:   "aggregate without inputs",
			reason: "missing computation inputs",
			mutate: func(def map[string]any) {
				set(f1gComputations(def)[1].(map[string]any), "inputs", []any{})
			},
		},
		{
			name:   "multiply_rate target not money",
			reason: "wrong type",
			mutate: func(def map[string]any) {
				f1gAppendField(def, map[string]any{"id": "box_06_note", "type": FieldTypeText, "required": false})
				comp := f1gComputation("box_06_note", FormulaKindMultiplyRate, "box_01_std_sales")
				set(comp, "rateTable", "standard")
				set(def, "computations", append(f1gComputations(def), comp))
			},
		},
		{
			name:   "multiply_rate input not money",
			reason: "wrong type",
			mutate: func(def map[string]any) {
				f1gAppendField(def, map[string]any{"id": "box_06_note", "type": FieldTypeText, "required": false})
				set(f1gComputations(def)[0].(map[string]any), "inputs", []any{"box_06_note"})
			},
		},
		{
			name:   "multiply_rate without one input",
			reason: "needs one input",
			mutate: func(def map[string]any) {
				set(f1gComputations(def)[0].(map[string]any), "inputs", []any{"box_01_std_sales", "box_03_input_vat"})
			},
		},
		{
			name:   "multiply_rate unknown rate table",
			reason: "unknown rate table",
			mutate: func(def map[string]any) {
				set(f1gComputations(def)[0].(map[string]any), "rateTable", "missing")
			},
		},
		{
			name:   "sum mixes money and text",
			reason: "wrong type",
			mutate: func(def map[string]any) {
				f1gAppendField(def, map[string]any{"id": "box_06_note", "type": FieldTypeText, "required": false})
				set(f1gComputations(def)[1].(map[string]any), "inputs", []any{"box_02_output_vat", "box_06_note"})
			},
		},
		{
			name:   "sum carries rate table",
			reason: "only inputs",
			mutate: func(def map[string]any) {
				set(f1gComputations(def)[1].(map[string]any), "rateTable", "standard")
			},
		},
		{
			name:   "clamp on text target",
			reason: "wrong type",
			mutate: func(def map[string]any) {
				f1gAppendField(def, map[string]any{"id": "box_06_note", "type": FieldTypeText, "required": false})
				set(def, "computations", append(f1gComputations(def),
					f1gComputation("box_06_note", FormulaKindClamp, "box_06_note")))
			},
		},
		{
			name:   "clamp without bounds",
			reason: "clamp needs a bound",
			mutate: func(def map[string]any) {
				f1gAppendField(def, map[string]any{"id": "box_06_clamped", "type": FieldTypeMoney, "required": false})
				set(def, "computations", append(f1gComputations(def),
					f1gComputation("box_06_clamped", FormulaKindClamp, "box_05_net_tax_due")))
			},
		},
		{
			name:   "clamp invalid amount bound",
			reason: "invalid clamp bound",
			mutate: func(def map[string]any) {
				f1gAppendField(def, map[string]any{"id": "box_06_clamped", "type": FieldTypeMoney, "required": false})
				comp := f1gComputation("box_06_clamped", FormulaKindClamp, "box_05_net_tax_due")
				set(comp, "min", "1.001")
				set(def, "computations", append(f1gComputations(def), comp))
			},
		},
		{
			name:   "clamp minimum exceeds maximum",
			reason: "minimum exceeds maximum",
			mutate: func(def map[string]any) {
				f1gAppendField(def, map[string]any{"id": "box_06_clamped", "type": FieldTypeMoney, "required": false})
				comp := f1gComputation("box_06_clamped", FormulaKindClamp, "box_05_net_tax_due")
				set(comp, "min", "10.00")
				set(comp, "max", "5.00")
				set(def, "computations", append(f1gComputations(def), comp))
			},
		},
		{
			name:   "clamp on whole number accepts bounds",
			reason: "",
			mutate: func(def map[string]any) {
				f1gAppendField(def, map[string]any{"id": "box_06_count", "type": FieldTypeWholeNumber, "required": false})
				f1gAppendField(def, map[string]any{"id": "box_07_clamped", "type": FieldTypeWholeNumber, "required": false})
				comp := f1gComputation("box_07_clamped", FormulaKindClamp, "box_06_count")
				set(comp, "min", "0")
				set(comp, "max", "10")
				set(def, "computations", append(f1gComputations(def), comp))
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pack, err := f1fLoad(t, func(_ map[string]any, defs map[string]map[string]any) {
				tc.mutate(defs[f1fVATFileOne])
			})
			if tc.reason == "" {
				if err != nil {
					t.Fatalf("load valid computation: %v", err)
				}
				if _, ok := pack.ReturnDefinition("vat_monthly", "2026-12-01"); !ok {
					t.Fatal("loaded pack lost vat_monthly definition")
				}
				return
			}
			assertNamedFailure(t, err, f1gDefinitionSetting, "")
			if !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("error %q does not contain %q", err, tc.reason)
			}
		})
	}
}
