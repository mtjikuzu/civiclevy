package filing_test

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/filing/formula"
)

func TestF1hReferenceVATValidatesBlockingAndWarningTiers(t *testing.T) {
	t.Parallel()
	pack, def, policy := f1gReferenceVATFormula(t)
	validate := func(t *testing.T, figures map[string]string) []formula.Issue {
		t.Helper()
		inputs := make(map[string]any, len(figures))
		for id, raw := range figures {
			inputs[id] = f1gReferenceMoney(t, pack, raw)
		}
		computed, err := formula.Evaluate(def, inputs, "2026-12-01", policy)
		if err != nil {
			t.Fatalf("Evaluate: %v", err)
		}
		issues, err := formula.Validate(def, inputs, computed, nil, policy)
		if err != nil {
			t.Fatalf("Validate: %v", err)
		}
		return issues
	}

	t.Run("wrong net tax is one blocking issue with the form reason", func(t *testing.T) {
		t.Parallel()
		issues := validate(t, map[string]string{
			"box_01_std_sales": "150000.00", "box_02_output_vat": "15000.00",
			"box_03_input_vat": "9000.00", "box_04_import_vat": "0.00",
			"box_05_net_tax_due": "5000.00",
		})
		if len(issues) != 1 || issues[0].Reason != "total_mismatch" || issues[0].Tier != formula.TierBlocking ||
			issues[0].Pointer != "/fields/box_05_net_tax_due" {
			t.Fatalf("issues = %+v, want one blocking total_mismatch at box 5", issues)
		}
	})

	t.Run("high input ratio is one warning and no blocking issue", func(t *testing.T) {
		t.Parallel()
		issues := validate(t, map[string]string{
			"box_01_std_sales": "100000.00", "box_02_output_vat": "10000.00",
			"box_03_input_vat": "9500.00", "box_04_import_vat": "0.00",
			"box_05_net_tax_due": "500.00",
		})
		if len(issues) != 1 || issues[0].Reason != "input_output_ratio_high" || issues[0].Tier != formula.TierWarning ||
			issues[0].Pointer != "/fields/box_03_input_vat" {
			t.Fatalf("issues = %+v, want one input_output_ratio_high warning", issues)
		}
	})

	t.Run("clean ordinary return has no issues", func(t *testing.T) {
		t.Parallel()
		issues := validate(t, map[string]string{
			"box_01_std_sales": "250000.00", "box_02_output_vat": "25000.00",
			"box_03_input_vat": "9000.00", "box_04_import_vat": "1000.00",
			"box_05_net_tax_due": "15000.00",
		})
		if len(issues) != 0 {
			t.Fatalf("issues = %+v, want none", issues)
		}
	})
}
