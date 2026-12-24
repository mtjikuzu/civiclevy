package formula_test

import (
	"errors"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/filing/formula"
)

func TestEvaluateAvailableSkipsComputationsBlockedByMissingInputs(t *testing.T) {
	t.Parallel()
	def := vatDefinition()
	def.Validations = []formula.ValidationRule{
		{
			Kind: formula.ValidationEqualsComputed, Tier: formula.TierBlocking,
			Reason: "total_mismatch", Pointer: "/fields/box_05_net_tax_due",
			Target: "box_05_net_tax_due",
		},
		{
			Kind: formula.ValidationCompare, Tier: formula.TierBlocking,
			Reason: "sales_floor", Pointer: "/fields/box_01_std_sales",
			Left: "box_01_std_sales", Operator: "gte", Value: "0.00",
		},
	}
	inputs := map[string]any{
		"box_01_std_sales":   mustMoney(t, testCurrency, 10000000),
		"box_03_input_vat":   mustMoney(t, testCurrency, 900000),
		"box_05_net_tax_due": mustMoney(t, testCurrency, 500000),
	}
	computed, err := formula.EvaluateAvailable(def, inputs, "2026-12-01", testPolicy())
	if err != nil {
		t.Fatalf("EvaluateAvailable: %v", err)
	}
	assertComputedMoney(t, computed, "box_02_output_vat", 1000000)
	if _, present := computed["box_05_net_tax_due"]; present {
		t.Fatalf("computed = %+v, want net tax skipped while box 4 is missing", computed)
	}
	issues, err := formula.ValidateAvailable(def, inputs, computed, nil, testPolicy())
	if err != nil || len(issues) != 0 {
		t.Fatalf("ValidateAvailable = %+v, %v; want no false failure on a missing computed total", issues, err)
	}

	full, err := formula.EvaluateAvailable(def, map[string]any{
		"box_01_std_sales":   inputs["box_01_std_sales"],
		"box_03_input_vat":   inputs["box_03_input_vat"],
		"box_04_import_vat":  mustMoney(t, testCurrency, 0),
		"box_05_net_tax_due": mustMoney(t, testCurrency, 500000),
	}, "2026-12-01", testPolicy())
	if err != nil {
		t.Fatalf("EvaluateAvailable full: %v", err)
	}
	issues, err = formula.ValidateAvailable(def, map[string]any{
		"box_01_std_sales":   inputs["box_01_std_sales"],
		"box_03_input_vat":   inputs["box_03_input_vat"],
		"box_04_import_vat":  mustMoney(t, testCurrency, 0),
		"box_05_net_tax_due": mustMoney(t, testCurrency, 500000),
	}, full, nil, testPolicy())
	if err != nil {
		t.Fatalf("ValidateAvailable full: %v", err)
	}
	assertIssue(t, issues, "total_mismatch", formula.TierBlocking, "/fields/box_05_net_tax_due")
}

func TestEvaluateAvailableStillRefusesMissingRuleAndBadInput(t *testing.T) {
	t.Parallel()
	def := vatDefinition()
	_, err := formula.EvaluateAvailable(def, map[string]any{
		"box_01_std_sales": mustMoney(t, testCurrency, 10000000),
	}, "2025-12-31", testPolicy())
	if !errors.Is(err, formula.ErrRuleMissing) {
		t.Fatalf("EvaluateAvailable missing rate = %v, want ErrRuleMissing", err)
	}
	if _, err := formula.EvaluateAvailable(def, map[string]any{
		"box_01_std_sales": "not money",
	}, "2026-12-01", testPolicy()); !errors.Is(err, formula.ErrInvalidValue) {
		t.Fatalf("EvaluateAvailable bad input = %v, want ErrInvalidValue", err)
	}
}
