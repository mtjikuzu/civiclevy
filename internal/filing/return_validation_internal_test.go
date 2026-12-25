package filing

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func f1jInternalPack() *countrypack.Pack {
	return &countrypack.Pack{Currency: "example", FractionalDigits: 2, Rounding: domain.HalfUp}
}

func f1jInternalDef() countrypack.ReturnDefinition {
	return countrypack.ReturnDefinition{
		ReturnType: "internal_form",
		Version:    1,
		Fields: []countrypack.ReturnField{
			{ID: "sales", Type: countrypack.FieldTypeMoney, Required: true},
			{ID: "tax", Type: countrypack.FieldTypeMoney, Required: true},
			{ID: "count", Type: countrypack.FieldTypeWholeNumber},
			{ID: "note", Type: countrypack.FieldTypeText},
		},
		Computations: []countrypack.Computation{
			{Target: "tax", Kind: "multiply_rate", Inputs: []string{"sales"}, RateTable: "standard"},
		},
		Validations: []countrypack.ValidationRule{
			{
				Kind: "equals_computed", Tier: "blocking", Reason: "total_mismatch",
				Pointer: "/fields/tax", Target: "tax",
			},
			{
				Kind: "compare", Tier: "warning", Reason: "sales_low",
				Pointer: "/fields/sales", Left: "sales", Operator: "gte", Value: "200000.00",
			},
			{
				Kind: "compare", Tier: "post_filing", Reason: "sales_floor",
				Pointer: "/fields/sales", Left: "sales", Operator: "gte", Value: "0.00",
				Visibility: "officer",
			},
		},
		RateTables: map[string]countrypack.RateTable{
			"standard": {Rows: []countrypack.RateRow{{From: "2026-01-01", Rate: "10"}}},
		},
	}
}

func f1jRaw(text string) json.RawMessage { return json.RawMessage(text) }

func TestF1jInternalMissingDraftFields(t *testing.T) {
	t.Parallel()
	pack := f1jInternalPack()
	issue, value, err := missingDraftField(
		countrypack.ReturnField{ID: "m", Type: countrypack.FieldTypeMoney, Required: true}, pack)
	if err != nil || issue == nil || issue.Reason != reasonFieldRequired || value != nil {
		t.Fatalf("required missing = %v, %v, %v", issue, value, err)
	}
	_, value, err = missingDraftField(
		countrypack.ReturnField{ID: "m", Type: countrypack.FieldTypeMoney}, pack)
	if err != nil || value.(domain.Money).MinorUnits() != 0 {
		t.Fatalf("optional money = %v, %v; want zero", value, err)
	}
	_, value, err = missingDraftField(
		countrypack.ReturnField{ID: "n", Type: countrypack.FieldTypeWholeNumber}, pack)
	if err != nil || value != int64(0) {
		t.Fatalf("optional whole = %v, %v; want zero", value, err)
	}
	_, value, err = missingDraftField(
		countrypack.ReturnField{ID: "t", Type: countrypack.FieldTypeText}, pack)
	if err != nil || value != nil {
		t.Fatalf("optional text = %v, %v; want absent", value, err)
	}
	badPack := &countrypack.Pack{FractionalDigits: 2, Rounding: domain.HalfUp}
	if _, _, err := missingDraftField(
		countrypack.ReturnField{ID: "m", Type: countrypack.FieldTypeMoney}, badPack); err == nil {
		t.Fatal("optional money with invalid pack = nil error, want refusal")
	}
}

func TestF1jInternalSavedDraftFields(t *testing.T) {
	t.Parallel()
	pack := f1jInternalPack()
	moneyField := countrypack.ReturnField{ID: "m", Type: countrypack.FieldTypeMoney}
	value, issue, err := savedDraftField(moneyField, pack, f1jRaw(`"-20.00"`))
	if err != nil || issue != nil || value.(domain.Money).MinorUnits() != -2000 {
		t.Fatalf("negative saved money = %v, %v, %v", value, issue, err)
	}
	rateField := countrypack.ReturnField{ID: "r", Type: countrypack.FieldTypeRate}
	value, issue, err = savedDraftField(rateField, pack, f1jRaw(`"10"`))
	if err != nil || issue != nil || value.(domain.Decimal).String() != "10" {
		t.Fatalf("saved rate = %v, %v, %v", value, issue, err)
	}
	value, issue, err = savedDraftField(moneyField, pack, f1jRaw(`123`))
	if err != nil || issue == nil || issue.Reason != reasonFieldWrongType || value != nil {
		t.Fatalf("bad saved money shape = %v, %v, %v", value, issue, err)
	}
	if _, err := formulaFieldValue(moneyField, int64(1), pack); err == nil {
		t.Fatal("money with wrong Go type = nil error, want refusal")
	}
	if _, err := formulaFieldValue(rateField, int64(1), pack); err == nil {
		t.Fatal("rate with wrong Go type = nil error, want refusal")
	}
	if _, err := parseDraftMoney("1.005", pack); err == nil {
		t.Fatal("excess precision money = nil error, want refusal")
	}
	if _, err := formulaFieldValue(countrypack.ReturnField{ID: "t", Type: countrypack.FieldTypeText}, "x", pack); err != nil {
		t.Fatalf("text field = %v", err)
	}
}

func TestF1jInternalValidateDraftForPeriod(t *testing.T) {
	t.Parallel()
	def := f1jInternalDef()
	pack := f1jInternalPack()
	fields := map[string]json.RawMessage{
		"sales": f1jRaw(`"100000.00"`),
		"tax":   f1jRaw(`"-5000.00"`),
	}
	result, err := validateDraftForPeriod(def, pack, "2026-12-01", fields)
	if err != nil {
		t.Fatalf("validateDraftForPeriod: %v", err)
	}
	if len(result.Issues) != 1 || result.Issues[0].Pointer != "/fields/tax" ||
		result.Issues[0].Reason != "total_mismatch" {
		t.Fatalf("issues = %+v, want total_mismatch", result.Issues)
	}
	if len(result.Warnings) != 1 || result.Warnings[0].Code != "sales_low" ||
		result.Warnings[0].Pointer != "/fields/sales" {
		t.Fatalf("warnings = %+v, want sales_low", result.Warnings)
	}
	if result.Computed["tax"] != "10000.00" {
		t.Fatalf("computed = %+v, want tax 10000.00", result.Computed)
	}

	badRule := def
	badRule.Validations = append([]countrypack.ValidationRule{{
		Kind: "unknown", Tier: "blocking", Reason: "bad", Pointer: "/fields/sales",
	}}, def.Validations...)
	if _, err := validateDraftForPeriod(badRule, pack, "2026-12-01", fields); err == nil {
		t.Fatal("invalid validation rule = nil error, want refusal")
	}

	inputError := countrypack.ReturnDefinition{
		ReturnType: "input_error",
		Version:    1,
		Fields:     []countrypack.ReturnField{{ID: "m", Type: countrypack.FieldTypeMoney}},
	}
	badPack := &countrypack.Pack{FractionalDigits: 2, Rounding: domain.HalfUp}
	if _, err := validateDraftForPeriod(inputError, badPack, "2026-12-01", nil); err == nil {
		t.Fatal("missing optional money with invalid pack = nil error, want refusal")
	}
}

func TestF1jInternalComputedWireConversions(t *testing.T) {
	t.Parallel()
	rate, err := domain.ParseDecimal("10", 9)
	if err != nil {
		t.Fatalf("ParseDecimal: %v", err)
	}
	money, err := domain.NewMoney("example", 2, 1500000)
	if err != nil {
		t.Fatalf("NewMoney: %v", err)
	}
	cases := []struct {
		name      string
		fieldType string
		value     any
		want      any
		fail      bool
	}{
		{"money", countrypack.FieldTypeMoney, money, "15000.00", false},
		{"money wrong", countrypack.FieldTypeMoney, int64(1), nil, true},
		{"rate", countrypack.FieldTypeRate, rate, "10", false},
		{"rate wrong", countrypack.FieldTypeRate, "10", nil, true},
		{"whole", countrypack.FieldTypeWholeNumber, int64(3), int64(3), false},
		{"whole wrong", countrypack.FieldTypeWholeNumber, "3", nil, true},
		{"boolean", countrypack.FieldTypeBoolean, true, true, false},
		{"boolean wrong", countrypack.FieldTypeBoolean, "true", nil, true},
		{"text", countrypack.FieldTypeText, "value", "value", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := computedValueForWire("x", tc.fieldType, tc.value)
			if (err != nil) != tc.fail || (!tc.fail && got != tc.want) {
				t.Fatalf("computedValueForWire = %v, %v; want %v fail=%v", got, err, tc.want, tc.fail)
			}
		})
	}
	def := countrypack.ReturnDefinition{Fields: []countrypack.ReturnField{{ID: "x", Type: countrypack.FieldTypeMoney}}}
	if _, err := computedValuesForWire(def, map[string]any{"x": int64(1)}); err == nil {
		t.Fatal("computedValuesForWire wrong type = nil error, want refusal")
	}
	if _, err := obligationPeriodStart(context.Background(), nil, "ob-1"); err == nil {
		t.Fatal("obligationPeriodStart without query = nil error, want refusal")
	}
	var nilService *ReturnService
	if _, err := nilService.ValidateDraft(context.Background(), auth.Principal{}, "return-1"); err == nil {
		t.Fatal("nil service ValidateDraft = nil error, want refusal")
	}
}
