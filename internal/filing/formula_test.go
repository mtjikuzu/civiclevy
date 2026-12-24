package filing_test

import (
	"errors"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/filing/formula"
)

func f1gReferenceVATFormula(t *testing.T) (*countrypack.Pack, formula.Definition, formula.Policy) {
	t.Helper()
	pack := f1fReferencePack(t)
	def, ok := pack.ReturnDefinition("vat_monthly", "2026-12-01")
	if !ok {
		t.Fatal("reference pack has no vat_monthly definition")
	}
	policy := formula.Policy{Currency: pack.Currency, Scale: pack.FractionalDigits, Rounding: pack.Rounding}
	return pack, filing.FormulaDefinition(def), policy
}

func f1gReferenceMoney(t *testing.T, pack *countrypack.Pack, raw string) domain.Money {
	t.Helper()
	money, err := pack.Money(raw)
	if err != nil {
		t.Fatalf("Money(%q): %v", raw, err)
	}
	return money
}

func TestF1gReferenceVATComputationsEvaluateExactly(t *testing.T) {
	t.Parallel()
	pack, def, policy := f1gReferenceVATFormula(t)
	computed, err := formula.Evaluate(def, map[string]any{
		"box_01_std_sales":  f1gReferenceMoney(t, pack, "100000.00"),
		"box_03_input_vat":  f1gReferenceMoney(t, pack, "0.00"),
		"box_04_import_vat": f1gReferenceMoney(t, pack, "0.00"),
	}, "2026-12-01", policy)
	if err != nil {
		t.Fatalf("Evaluate output tax: %v", err)
	}
	f1gAssertComputedMinor(t, computed, "box_02_output_vat", 1000000)
	f1gAssertComputedMinor(t, computed, "box_05_net_tax_due", 1000000)

	computed, err = formula.Evaluate(def, map[string]any{
		"box_01_std_sales":  f1gReferenceMoney(t, pack, "150000.00"),
		"box_03_input_vat":  f1gReferenceMoney(t, pack, "9000.00"),
		"box_04_import_vat": f1gReferenceMoney(t, pack, "0.00"),
	}, "2026-12-01", policy)
	if err != nil {
		t.Fatalf("Evaluate net tax: %v", err)
	}
	f1gAssertComputedMinor(t, computed, "box_02_output_vat", 1500000)
	f1gAssertComputedMinor(t, computed, "box_05_net_tax_due", 600000)
}

func f1gAssertComputedMinor(t *testing.T, computed map[string]any, id string, want int64) {
	t.Helper()
	value, ok := computed[id].(domain.Money)
	if !ok {
		t.Fatalf("%s = %T, want domain.Money", id, computed[id])
	}
	if value.MinorUnits() != want {
		t.Fatalf("%s minor = %d, want %d", id, value.MinorUnits(), want)
	}
}

func TestF1gReferenceVATComputationWithoutRateRowIsRuleMissing(t *testing.T) {
	t.Parallel()
	pack, def, policy := f1gReferenceVATFormula(t)
	computed, err := formula.Evaluate(def, map[string]any{
		"box_01_std_sales":  f1gReferenceMoney(t, pack, "100000.00"),
		"box_03_input_vat":  f1gReferenceMoney(t, pack, "0.00"),
		"box_04_import_vat": f1gReferenceMoney(t, pack, "0.00"),
	}, "2025-12-31", policy)
	if err == nil || computed != nil {
		t.Fatalf("Evaluate on day before rate row = %v, %v; want no result and refusal", computed, err)
	}
	if !errors.Is(err, formula.ErrRuleMissing) {
		t.Fatalf("error = %v, want ErrRuleMissing", err)
	}
	var missing *formula.RuleMissingError
	if !errors.As(err, &missing) || missing.Conflict().Reason != domain.ReasonRuleMissing {
		t.Fatalf("missing rate error = %+v, %v", missing, err)
	}
}
