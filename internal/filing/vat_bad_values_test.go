package filing_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing/formula"
)

var vatBaseline = map[string]string{
	"box_01_std_sales":   "250000.00",
	"box_02_output_vat":  "25000.00",
	"box_03_input_vat":   "9000.00",
	"box_04_import_vat":  "1000.00",
	"box_05_net_tax_due": "15000.00",
}

// vatBadMoneyRawValues are the malformed wire values from the Filing
// bad-values table. Every value must be refused by the pack money parser and
// by the formula evaluator for every money field the pack declares.
var vatBadMoneyRawValues = []string{
	"abc",
	"250000.005",
	"250,000.00",
	"123456789012345.00",
	"",
}

func vatTypedInputs(t *testing.T, pack *countrypack.Pack, values map[string]string) map[string]any {
	t.Helper()
	inputs := make(map[string]any, len(values))
	for id, raw := range values {
		inputs[id] = vatMoney(t, pack, raw)
	}
	return inputs
}

func vatMoney(t *testing.T, pack *countrypack.Pack, raw string) domain.Money {
	t.Helper()
	if negative := strings.HasPrefix(raw, "-"); negative {
		value, err := pack.Money(strings.TrimPrefix(raw, "-"))
		if err != nil {
			t.Fatalf("Money(%q): %v", raw, err)
		}
		money, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, -value.MinorUnits())
		if err != nil {
			t.Fatalf("negative Money(%q): %v", raw, err)
		}
		return money
	}
	return f1gReferenceMoney(t, pack, raw)
}

// TestFilingVATBadValuesTableCoversPackFieldList ties the VAT bad-values table
// to the form's field list. Adding a field to the pack without extending the
// table fails here before any route can omit validation for the new field.
func TestFilingVATBadValuesTableCoversPackFieldList(t *testing.T) {
	t.Parallel()
	pack := f1fReferencePack(t)
	def, ok := pack.ReturnDefinition("vat_monthly", "2026-12-01")
	if !ok {
		t.Fatal("reference pack has no vat_monthly definition")
	}
	packFields := make(map[string]bool, len(def.Fields))
	for _, field := range def.Fields {
		if field.Type != countrypack.FieldTypeMoney {
			t.Fatalf("VAT field %s has type %q; the bad-values table covers money fields", field.ID, field.Type)
		}
		packFields[field.ID] = true
		if _, covered := vatBaseline[field.ID]; !covered {
			t.Errorf("VAT field %s has no valid baseline in the bad-values table", field.ID)
		}
	}
	for id := range vatBaseline {
		if !packFields[id] {
			t.Errorf("bad-values table names field %s, which the pack form does not define", id)
		}
	}
	if len(vatBadMoneyRawValues) == 0 {
		t.Fatal("VAT bad-values table has no malformed money values")
	}
}

func TestFilingVATBadRawMoneyValuesAreRefusedForEveryField(t *testing.T) {
	t.Parallel()
	pack, def, policy := f1gReferenceVATFormula(t)
	packDef, ok := pack.ReturnDefinition("vat_monthly", "2026-12-01")
	if !ok {
		t.Fatal("reference pack has no vat_monthly definition")
	}
	for _, field := range packDef.Fields {
		raw, ok := vatBaseline[field.ID]
		if !ok {
			t.Fatalf("field %s has no baseline", field.ID)
		}
		if _, err := pack.Money(raw); err != nil {
			t.Fatalf("baseline %s=%q refused: %v", field.ID, raw, err)
		}
		for _, bad := range vatBadMoneyRawValues {
			if _, err := pack.Money(bad); err == nil {
				t.Errorf("field %s accepted malformed money %q", field.ID, bad)
			}
			inputs := vatTypedInputs(t, pack, vatBaseline)
			inputs[field.ID] = bad
			if _, err := formula.Evaluate(def, inputs, "2026-12-01", policy); !errors.Is(err, formula.ErrInvalidValue) {
				t.Errorf("field %s with raw value %q: Evaluate error = %v, want ErrInvalidValue", field.ID, bad, err)
			}
			inputs = vatTypedInputs(t, pack, vatBaseline)
			inputs[field.ID] = 250000
			if _, err := formula.Evaluate(def, inputs, "2026-12-01", policy); !errors.Is(err, formula.ErrInvalidValue) {
				t.Errorf("field %s with JSON number: Evaluate error = %v, want ErrInvalidValue", field.ID, err)
			}
		}
	}
	inputs := vatTypedInputs(t, pack, vatBaseline)
	inputs["box_99"] = f1gReferenceMoney(t, pack, "1.00")
	if _, err := formula.Evaluate(def, inputs, "2026-12-01", policy); !errors.Is(err, formula.ErrInvalidValue) ||
		!strings.Contains(err.Error(), "box_99") {
		t.Fatalf("unknown field error = %v, want ErrInvalidValue naming box_99", err)
	}
}

func TestFilingVATContentValidationRefusesBadValues(t *testing.T) {
	t.Parallel()
	pack, def, policy := f1gReferenceVATFormula(t)
	evaluate := func(t *testing.T, values map[string]string) []formula.Issue {
		t.Helper()
		inputs := vatTypedInputs(t, pack, values)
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
	assertOneIssue := func(t *testing.T, issues []formula.Issue, reason, tier, pointer string) {
		t.Helper()
		if len(issues) != 1 || issues[0].Reason != reason || issues[0].Tier != tier ||
			issues[0].Pointer != pointer || issues[0].Detail == "" {
			t.Fatalf("issues = %+v, want one %s %s at %s with detail", issues, tier, reason, pointer)
		}
	}

	t.Run("valid F1 passes", func(t *testing.T) {
		t.Parallel()
		if issues := evaluate(t, vatBaseline); len(issues) != 0 {
			t.Fatalf("issues = %+v, want none", issues)
		}
	})
	t.Run("wrong net tax is blocking total_mismatch", func(t *testing.T) {
		t.Parallel()
		values := cloneVATValues(vatBaseline)
		values["box_05_net_tax_due"] = "14000.00"
		assertOneIssue(t, evaluate(t, values), "total_mismatch", formula.TierBlocking,
			"/fields/box_05_net_tax_due")
	})
	t.Run("high input ratio is warning input_output_ratio_high", func(t *testing.T) {
		t.Parallel()
		values := cloneVATValues(vatBaseline)
		values["box_03_input_vat"] = "22000.00"
		values["box_05_net_tax_due"] = "2000.00"
		assertOneIssue(t, evaluate(t, values), "input_output_ratio_high", formula.TierWarning,
			"/fields/box_03_input_vat")
	})
	t.Run("consistent negative net tax is an accepted refund", func(t *testing.T) {
		t.Parallel()
		values := cloneVATValues(vatBaseline)
		values["box_03_input_vat"] = "15000.00"
		values["box_04_import_vat"] = "12000.00"
		values["box_05_net_tax_due"] = "-2000.00"
		if issues := evaluate(t, values); len(issues) != 0 {
			t.Fatalf("issues = %+v, want accepted refund", issues)
		}
	})
}

func cloneVATValues(values map[string]string) map[string]string {
	out := make(map[string]string, len(values))
	for id, raw := range values {
		out[id] = raw
	}
	return out
}
