package formula_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/filing/formula"
)

func f5gAutoRule(target, pointer string) formula.ValidationRule {
	return formula.ValidationRule{
		Kind: formula.ValidationEqualsComputed, Mode: formula.ValidationModeAutoCorrect,
		Tier: formula.TierBlocking, Reason: "total_mismatch", Pointer: pointer,
		Target: target, Tolerance: 100,
	}
}

func TestF5gAutoCorrectionsReportEachChangedLineWithinTolerance(t *testing.T) {
	t.Parallel()
	rule := f5gAutoRule("box_05_net_tax_due", "/fields/box_05_net_tax_due")
	def := vatValidationDefinition(rule)

	t.Run("differs within tolerance", func(t *testing.T) {
		t.Parallel()
		inputs := vatInputs(t, 15000000, 1500000, 900000, 0, 599950)
		computed, err := formula.Evaluate(def, inputs, "2026-12-01", testPolicy())
		if err != nil {
			t.Fatalf("Evaluate: %v", err)
		}
		corrections, err := formula.AutoCorrections(def, inputs, computed)
		if err != nil {
			t.Fatalf("AutoCorrections: %v", err)
		}
		if len(corrections) != 1 {
			t.Fatalf("corrections = %+v, want one", corrections)
		}
		got := corrections[0]
		if got.Pointer != "/fields/box_05_net_tax_due" || got.Target != "box_05_net_tax_due" ||
			got.Original.MinorUnits() != 599950 || got.Corrected.MinorUnits() != 600000 ||
			got.Difference.MinorUnits() != -50 {
			t.Fatalf("correction = %+v", got)
		}
	})

	t.Run("equal value needs no correction", func(t *testing.T) {
		t.Parallel()
		inputs := vatInputs(t, 15000000, 1500000, 900000, 0, 600000)
		computed, err := formula.Evaluate(def, inputs, "2026-12-01", testPolicy())
		if err != nil {
			t.Fatalf("Evaluate: %v", err)
		}
		corrections, err := formula.AutoCorrections(def, inputs, computed)
		if err != nil || len(corrections) != 0 {
			t.Fatalf("AutoCorrections = %+v, %v; want none", corrections, err)
		}
	})

	t.Run("at tolerance is accepted", func(t *testing.T) {
		t.Parallel()
		inputs := vatInputs(t, 15000000, 1500000, 900000, 0, 599900)
		computed, err := formula.Evaluate(def, inputs, "2026-12-01", testPolicy())
		if err != nil {
			t.Fatalf("Evaluate: %v", err)
		}
		corrections, err := formula.AutoCorrections(def, inputs, computed)
		if err != nil || len(corrections) != 1 ||
			corrections[0].Difference.MinorUnits() != -100 {
			t.Fatalf("AutoCorrections = %+v, %v; want one correction of -100", corrections, err)
		}
	})

	t.Run("above tolerance is a typed refusal", func(t *testing.T) {
		t.Parallel()
		inputs := vatInputs(t, 15000000, 1500000, 900000, 0, 599899)
		computed, err := formula.Evaluate(def, inputs, "2026-12-01", testPolicy())
		if err != nil {
			t.Fatalf("Evaluate: %v", err)
		}
		corrections, err := formula.AutoCorrections(def, inputs, computed)
		if !errors.Is(err, formula.ErrInvalidValue) || len(corrections) != 0 ||
			!strings.Contains(err.Error(), "above tolerance") {
			t.Fatalf("AutoCorrections = %+v, %v; want ErrInvalidValue above tolerance",
				corrections, err)
		}
	})
}

func TestF5gAutoCorrectionsCoverMultipleRulesAndSkippedInputs(t *testing.T) {
	t.Parallel()
	def := vatValidationDefinition(
		f5gAutoRule("box_02_output_vat", "/fields/box_02_output_vat"),
		f5gAutoRule("box_05_net_tax_due", "/fields/box_05_net_tax_due"),
	)
	inputs := vatInputs(t, 15000000, 1499950, 900000, 0, 599950)
	computed, err := formula.Evaluate(def, inputs, "2026-12-01", testPolicy())
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	corrections, err := formula.AutoCorrections(def, inputs, computed)
	if err != nil || len(corrections) != 2 {
		t.Fatalf("AutoCorrections = %+v, %v; want two corrections", corrections, err)
	}
	if corrections[0].Target != "box_02_output_vat" ||
		corrections[0].Difference.MinorUnits() != -50 ||
		corrections[1].Target != "box_05_net_tax_due" ||
		corrections[1].Difference.MinorUnits() != -50 {
		t.Fatalf("corrections = %+v", corrections)
	}

	onlyOne := vatValidationDefinition(formula.ValidationRule{
		Kind: formula.ValidationEqualsComputed, Tier: formula.TierBlocking,
		Reason: "total_mismatch", Pointer: "/fields/box_05_net_tax_due",
		Target: "box_05_net_tax_due",
	})
	inputs = vatInputs(t, 15000000, 1500000, 900000, 0, 599950)
	computed, err = formula.Evaluate(onlyOne, inputs, "2026-12-01", testPolicy())
	if err != nil {
		t.Fatalf("Evaluate without auto_correct: %v", err)
	}
	corrections, err = formula.AutoCorrections(onlyOne, inputs, computed)
	if err != nil || len(corrections) != 0 {
		t.Fatalf("AutoCorrections without auto_correct = %+v, %v; want none", corrections, err)
	}

	missing := cloneVATValuesForFormula(t, inputs)
	delete(missing, "box_05_net_tax_due")
	corrections, err = formula.AutoCorrections(def, missing, computed)
	if err != nil || len(corrections) != 0 {
		t.Fatalf("AutoCorrections with missing input = %+v, %v; want none", corrections, err)
	}
}

func cloneVATValuesForFormula(t *testing.T, inputs map[string]any) map[string]any {
	t.Helper()
	out := make(map[string]any, len(inputs))
	for id, value := range inputs {
		out[id] = value
	}
	return out
}

func TestF5gAutoCorrectionsRefuseBadValuesAndUnits(t *testing.T) {
	t.Parallel()
	rule := f5gAutoRule("amount", "/fields/amount")
	def := formula.Definition{
		Fields:      []formula.Field{{ID: "amount", Type: formula.FieldTypeMoney}},
		Validations: []formula.ValidationRule{rule},
	}
	money := mustMoney(t, testCurrency, 1000)
	cases := []struct {
		name     string
		inputs   map[string]any
		computed map[string]any
	}{
		{"missing computed", map[string]any{"amount": money}, map[string]any{}},
		{"declared not money", map[string]any{"amount": "10.00"}, map[string]any{"amount": money}},
		{"computed not money", map[string]any{"amount": money}, map[string]any{"amount": "10.00"}},
		{"unit mismatch", map[string]any{"amount": mustMoney(t, "other", 1000)},
			map[string]any{"amount": money}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			corrections, err := formula.AutoCorrections(def, tc.inputs, tc.computed)
			if !errors.Is(err, formula.ErrInvalidValue) || len(corrections) != 0 {
				t.Fatalf("AutoCorrections = %+v, %v; want ErrInvalidValue", corrections, err)
			}
		})
	}
}

func TestF5gValidateRejectsInvalidValidationModes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		rule formula.ValidationRule
		want string
	}{
		{
			name: "unknown mode",
			rule: formula.ValidationRule{
				Kind: formula.ValidationEqualsComputed, Mode: "manual", Tier: formula.TierBlocking,
				Reason: "total_mismatch", Pointer: "/fields/box_05_net_tax_due",
				Target: "box_05_net_tax_due",
			},
			want: "unknown mode",
		},
		{
			name: "mode on another kind",
			rule: formula.ValidationRule{
				Kind: formula.ValidationCompare, Mode: formula.ValidationModeAutoCorrect,
				Tier: formula.TierBlocking, Reason: "compare_rule", Pointer: "/fields/box_03_input_vat",
			},
			want: "mode applies only to equals_computed",
		},
		{
			name: "auto_correct on warning tier",
			rule: formula.ValidationRule{
				Kind: formula.ValidationEqualsComputed, Mode: formula.ValidationModeAutoCorrect,
				Tier: formula.TierWarning, Reason: "total_mismatch",
				Pointer: "/fields/box_05_net_tax_due", Target: "box_05_net_tax_due",
			},
			want: "auto_correct requires blocking tier",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			def := vatValidationDefinition(tc.rule)
			_, err := formula.Validate(def, nil, nil, nil, testPolicy())
			if !errors.Is(err, formula.ErrInvalidDefinition) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Validate error = %v, want ErrInvalidDefinition containing %q", err, tc.want)
			}
		})
	}
}
