package formula

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func internalPolicy() Policy {
	return Policy{Currency: "example", Scale: 2, Rounding: domain.HalfUp}
}

func internalMoney(t *testing.T, minor int64) domain.Money {
	t.Helper()
	money, err := domain.NewMoney("example", 2, minor)
	if err != nil {
		t.Fatalf("NewMoney: %v", err)
	}
	return money
}

func TestF1hValidateInvalidPolicyAndRuleDispatch(t *testing.T) {
	t.Parallel()
	def := Definition{Fields: []Field{{ID: "amount", Type: FieldTypeMoney}}}
	if _, err := Validate(def, nil, nil, nil, Policy{Currency: "example", Scale: 2, Rounding: "floor"}); err == nil {
		t.Fatal("Validate invalid policy = nil error, want refusal")
	}
	rule := ValidationRule{Kind: "unknown", Tier: TierBlocking, Reason: "r", Pointer: "/x"}
	if _, err := evaluateRule(rule, ruleContext{fields: map[string]Field{}, policy: internalPolicy()}); err == nil {
		t.Fatal("evaluateRule unknown kind = nil error, want refusal")
	}
}

func TestF1hGuardValueRejectsEveryWrongType(t *testing.T) {
	t.Parallel()
	rate, err := domain.ParseDecimal("10", 9)
	if err != nil {
		t.Fatalf("ParseDecimal: %v", err)
	}
	policy := internalPolicy()
	cases := []struct {
		name  string
		field Field
		value any
	}{
		{name: "money not money", field: Field{ID: "f", Type: FieldTypeMoney}, value: "10.00"},
		{name: "money wrong unit", field: Field{ID: "f", Type: FieldTypeMoney}, value: mustOtherMoney(t)},
		{name: "whole", field: Field{ID: "f", Type: FieldTypeWholeNumber}, value: 10},
		{name: "rate", field: Field{ID: "f", Type: FieldTypeRate}, value: "10"},
		{name: "date", field: Field{ID: "f", Type: FieldTypeDate}, value: 10},
		{name: "text", field: Field{ID: "f", Type: FieldTypeText}, value: 10},
		{name: "choice", field: Field{ID: "f", Type: FieldTypeChoice}, value: 10},
		{name: "boolean", field: Field{ID: "f", Type: FieldTypeBoolean}, value: "true"},
		{name: "unknown type", field: Field{ID: "f", Type: "object"}, value: "x"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := guardVariables([]Field{tc.field}, map[string]any{"f": tc.value}, nil, policy); err == nil {
				t.Fatal("guardVariables wrong value = nil error, want refusal")
			}
		})
	}
	if _, err := guardVariables([]Field{{ID: "f", Type: FieldTypeMoney}}, map[string]any{"f": internalMoney(t, 1)}, nil, Policy{Currency: "", Scale: 2, Rounding: domain.HalfUp}); err == nil {
		t.Fatal("guardVariables invalid policy = nil error, want refusal")
	}
	validCases := []struct {
		field Field
		value any
	}{
		{field: Field{ID: "f", Type: FieldTypeMoney}, value: internalMoney(t, 10)},
		{field: Field{ID: "f", Type: FieldTypeWholeNumber}, value: int64(10)},
		{field: Field{ID: "f", Type: FieldTypeRate}, value: rate},
		{field: Field{ID: "f", Type: FieldTypeDate}, value: "2026-01-01"},
		{field: Field{ID: "f", Type: FieldTypeText}, value: "text"},
		{field: Field{ID: "f", Type: FieldTypeBoolean}, value: true},
	}
	for _, tc := range validCases {
		vars, err := guardVariables([]Field{tc.field}, map[string]any{"f": tc.value}, nil, policy)
		if err != nil || len(vars) != 1 {
			t.Fatalf("guardVariables valid %+v = %v, %v", tc.field, vars, err)
		}
	}
}

func mustOtherMoney(t *testing.T) domain.Money {
	t.Helper()
	money, err := domain.NewMoney("other", 2, 1)
	if err != nil {
		t.Fatalf("NewMoney: %v", err)
	}
	return money
}

func TestF1hEqualsAndCompareDefensiveRefusals(t *testing.T) {
	t.Parallel()
	rule := ValidationRule{
		Kind: ValidationEqualsComputed, Tier: TierBlocking, Reason: "r",
		Pointer: "/fields/total", Target: "total",
	}
	computed := map[string]any{"total": internalMoney(t, 100)}
	if issues, err := evaluateEqualsComputed(rule, nil, computed, false); err != nil || len(issues) != 0 {
		t.Fatalf("missing declared = %+v, %v; want skipped", issues, err)
	}
	if _, err := evaluateEqualsComputed(rule, map[string]any{"total": internalMoney(t, 100)}, nil, false); err == nil {
		t.Fatal("missing computed = nil error, want refusal")
	}
	if _, err := evaluateEqualsComputed(rule, map[string]any{"total": "x"}, computed, false); err == nil {
		t.Fatal("declared wrong type = nil error, want refusal")
	}
	if _, err := evaluateEqualsComputed(rule, map[string]any{"total": internalMoney(t, 100)}, map[string]any{"total": int64(1)}, false); err == nil {
		t.Fatal("computed wrong type = nil error, want refusal")
	}
	if _, err := evaluateEqualsComputed(rule, map[string]any{"total": mustOtherMoney(t)}, computed, false); err == nil {
		t.Fatal("different money units = nil error, want refusal")
	}
	if _, err := absoluteMoneyDifference(mustOtherMoney(t), internalMoney(t, 1)); err == nil {
		t.Fatal("absoluteMoneyDifference different units = nil error, want refusal")
	}

	fields := map[string]Field{
		"left":  {ID: "left", Type: FieldTypeMoney},
		"right": {ID: "right", Type: FieldTypeMoney},
	}
	compare := ValidationRule{
		Kind: ValidationCompare, Tier: TierBlocking, Reason: "c",
		Pointer: "/fields/left", Left: "left", Operator: "eq", Right: "right",
	}
	if _, err := evaluateCompare(compare, map[string]Field{}, nil, nil, internalPolicy()); err == nil {
		t.Fatal("unknown left field = nil error, want refusal")
	}
	if issues, err := evaluateCompare(compare, fields, map[string]any{"right": internalMoney(t, 1)}, nil, internalPolicy()); err != nil || len(issues) != 0 {
		t.Fatalf("missing left = %+v, %v; want skipped", issues, err)
	}
	if issues, err := evaluateCompare(compare, fields, map[string]any{"left": internalMoney(t, 1)}, nil, internalPolicy()); err != nil || len(issues) != 0 {
		t.Fatalf("missing right = %+v, %v; want skipped", issues, err)
	}
	if _, err := evaluateCompare(compare, fields, map[string]any{
		"left":  internalMoney(t, 1),
		"right": mustOtherMoney(t),
	}, nil, internalPolicy()); err == nil {
		t.Fatal("incompatible money compare = nil error, want refusal")
	}
	literalRule := compare
	literalRule.Right = ""
	literalRule.Value = "bad"
	if _, _, err := resolveCompareRight(literalRule, FieldTypeMoney, nil, nil, internalPolicy()); err == nil {
		t.Fatal("resolveCompareRight invalid literal = nil error, want refusal")
	}
	if _, err := evaluateCompare(literalRule, fields, map[string]any{"left": internalMoney(t, 1)}, nil, internalPolicy()); err == nil {
		t.Fatal("evaluateCompare invalid literal = nil error, want refusal")
	}
}

func TestF1hScheduleAndToleranceRefusals(t *testing.T) {
	t.Parallel()
	policy := internalPolicy()
	if _, err := sumScheduleColumn(FieldTypeMoney, []map[string]any{{"c": "x"}}, "c", policy); err == nil {
		t.Fatal("money column not money = nil error, want refusal")
	}
	if _, err := sumScheduleColumn(FieldTypeMoney, []map[string]any{
		{"c": internalMoney(t, int64(^uint64(0)>>1))}, {"c": internalMoney(t, 1)},
	}, "c", policy); err == nil {
		t.Fatal("money column overflow = nil error, want refusal")
	}
	if _, err := sumScheduleColumn(FieldTypeWholeNumber, []map[string]any{{"c": "x"}}, "c", policy); err == nil {
		t.Fatal("whole column not number = nil error, want refusal")
	}
	if _, err := sumScheduleColumn(FieldTypeText, nil, "c", policy); err == nil {
		t.Fatal("text sum = nil error, want refusal")
	}
	if _, err := compareWithinTolerance(FieldTypeMoney, "x", internalMoney(t, 1), 0); err == nil {
		t.Fatal("money target wrong type = nil error, want refusal")
	}
	if _, err := compareWithinTolerance(FieldTypeMoney, internalMoney(t, 1), "x", 0); err == nil {
		t.Fatal("money sum wrong type = nil error, want refusal")
	}
	if _, err := compareWithinTolerance(FieldTypeWholeNumber, "x", int64(1), 0); err == nil {
		t.Fatal("whole target wrong type = nil error, want refusal")
	}
	if _, err := compareWithinTolerance(FieldTypeWholeNumber, int64(1), "x", 0); err == nil {
		t.Fatal("whole sum wrong type = nil error, want refusal")
	}
	if _, err := compareWithinTolerance(FieldTypeText, "a", "a", 0); err == nil {
		t.Fatal("text tolerance = nil error, want refusal")
	}

	rule := ValidationRule{
		Kind: ValidationScheduleSumEqual, Tier: TierBlocking, Reason: "s",
		Pointer: "/fields/total", Target: "total", Schedule: "rows", Column: "c",
	}
	if _, err := evaluateScheduleSumEquals(rule, map[string]Field{}, nil, nil, nil, policy); err == nil {
		t.Fatal("unknown target = nil error, want refusal")
	}
	fields := map[string]Field{"total": {ID: "total", Type: FieldTypeMoney}}
	if issues, err := evaluateScheduleSumEquals(rule, fields, nil, nil, nil, policy); err != nil || len(issues) != 0 {
		t.Fatalf("missing target = %+v, %v; want skipped", issues, err)
	}
}

func TestF1hRowCompareRefusalsAndDynamicTypes(t *testing.T) {
	t.Parallel()
	policy := internalPolicy()
	rate, err := domain.ParseDecimal("10", 9)
	if err != nil {
		t.Fatalf("ParseDecimal: %v", err)
	}
	types := map[string]any{
		FieldTypeMoney:       internalMoney(t, 1),
		FieldTypeWholeNumber: int64(1),
		FieldTypeRate:        rate,
		FieldTypeBoolean:     true,
		FieldTypeText:        "x",
	}
	for wantType, value := range types {
		if got := dynamicFieldType(value); got != wantType {
			t.Fatalf("dynamicFieldType(%v) = %s, want %s", value, got, wantType)
		}
	}
	rule := ValidationRule{
		Kind: ValidationRowCompare, Tier: TierBlocking, Reason: "row",
		Pointer: "/schedules/s/rows/{row}/x", Schedule: "s",
		Left: "x", Operator: "eq", Right: "y",
	}
	if _, err := evaluateRowCompare(rule, map[string][]map[string]any{"s": {{"y": 1}}}, policy); err == nil {
		t.Fatal("missing left cell = nil error, want refusal")
	}
	if _, err := evaluateRowCompare(rule, map[string][]map[string]any{"s": {{"x": int64(1)}}}, policy); err == nil {
		t.Fatal("missing right cell = nil error, want refusal")
	}
	if _, err := evaluateRowCompare(rule, map[string][]map[string]any{"s": {{"x": int64(1), "y": "x"}}}, policy); err == nil {
		t.Fatal("mismatched row types = nil error, want refusal")
	}
	literal := rule
	literal.Right = ""
	literal.Value = "bad"
	if _, err := evaluateRowCompare(literal, map[string][]map[string]any{"s": {{"x": internalMoney(t, 1)}}}, policy); err == nil {
		t.Fatal("invalid row literal = nil error, want refusal")
	}
}

func TestF1hOperatorAndLiteralHelpers(t *testing.T) {
	t.Parallel()
	policy := internalPolicy()
	rate, err := domain.ParseDecimal("10", 9)
	if err != nil {
		t.Fatalf("ParseDecimal: %v", err)
	}
	for _, operator := range []string{"eq", "ne", "lt", "lte", "gt", "gte"} {
		if _, err := applyOrder(operator, 0); err != nil {
			t.Fatalf("applyOrder(%s): %v", operator, err)
		}
	}
	if _, err := applyOrder("like", 0); err == nil {
		t.Fatal("applyOrder invalid = nil error, want refusal")
	}
	if compareInt64(1, 2) != -1 || compareInt64(2, 1) != 1 || compareInt64(1, 1) != 0 {
		t.Fatal("compareInt64 ordering mismatch")
	}
	if order, err := compareDecimal(rate, rate); err != nil || order != 0 {
		t.Fatalf("compareDecimal equal = %d, %v", order, err)
	}
	if _, err := compareDecimal(domain.Decimal{}, rate); err == nil {
		t.Fatal("compareDecimal invalid left = nil error, want refusal")
	}
	if _, err := compareDecimal(rate, domain.Decimal{}); err == nil {
		t.Fatal("compareDecimal invalid right = nil error, want refusal")
	}
	if _, err := holdsOperator("eq", internalMoney(t, 1), int64(1)); err == nil {
		t.Fatal("money vs int = nil error, want refusal")
	}
	if _, err := holdsOperator("eq", int64(1), "x"); err == nil {
		t.Fatal("int vs string = nil error, want refusal")
	}
	if _, err := holdsOperator("eq", "x", int64(1)); err == nil {
		t.Fatal("string vs int = nil error, want refusal")
	}
	if _, err := holdsOperator("eq", rate, "10"); err == nil {
		t.Fatal("rate vs string = nil error, want refusal")
	}
	if _, err := holdsOperator("eq", domain.Decimal{}, rate); err == nil {
		t.Fatal("invalid decimal rate = nil error, want refusal")
	}
	if _, err := holdsOperator("lt", true, true); err == nil {
		t.Fatal("boolean ordering = nil error, want refusal")
	}
	if _, err := holdsOperator("eq", true, "true"); err == nil {
		t.Fatal("bool vs string = nil error, want refusal")
	}
	if _, err := holdsOperator("eq", int32(1), int32(1)); err == nil {
		t.Fatal("unsupported left type = nil error, want refusal")
	}
	if _, err := holdsOperator("eq", mustOtherMoney(t), internalMoney(t, 1)); err == nil {
		t.Fatal("incompatible money = nil error, want refusal")
	}
	if holds, err := holdsOperator("eq", true, true); err != nil || !holds {
		t.Fatalf("bool eq = %v, %v", holds, err)
	}
	if holds, err := holdsOperator("ne", true, false); err != nil || !holds {
		t.Fatalf("bool ne = %v, %v", holds, err)
	}
	if _, ok := mustParseValidationLiteral(t, FieldTypeText, "text", policy).(string); !ok {
		t.Fatal("text literal is not string")
	}
	for _, tc := range []struct {
		fieldType string
		raw       string
	}{
		{fieldType: FieldTypeMoney, raw: "bad"},
		{fieldType: FieldTypeWholeNumber, raw: "bad"},
		{fieldType: FieldTypeRate, raw: "bad"},
		{fieldType: FieldTypeDate, raw: "bad"},
		{fieldType: FieldTypeBoolean, raw: "yes"},
	} {
		if _, err := parseValidationLiteral(tc.fieldType, tc.raw, policy); err == nil {
			t.Fatalf("parseValidationLiteral(%s, %q) = nil error, want refusal", tc.fieldType, tc.raw)
		}
	}
	if value, err := parseValidationLiteral(FieldTypeMoney, "-0.05", policy); err != nil || value.(domain.Money).MinorUnits() != -5 {
		t.Fatalf("negative money literal = %v, %v", value, err)
	}
	if _, err := parseValidationLiteral(FieldTypeMoney, "-bad", policy); err == nil {
		t.Fatal("negative invalid money literal = nil error, want refusal")
	}
}

func mustParseValidationLiteral(t *testing.T, fieldType, raw string, policy Policy) any {
	t.Helper()
	value, err := parseValidationLiteral(fieldType, raw, policy)
	if err != nil {
		t.Fatalf("parseValidationLiteral(%s, %q): %v", fieldType, raw, err)
	}
	return value
}
