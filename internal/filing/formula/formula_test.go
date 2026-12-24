package formula_test

import (
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing/formula"
)

const testCurrency = "example"

func testPolicy() formula.Policy {
	return formula.Policy{Currency: testCurrency, Scale: 2, Rounding: domain.HalfUp}
}

func mustMoney(t *testing.T, currency string, minor int64) domain.Money {
	t.Helper()
	money, err := domain.NewMoney(currency, 2, minor)
	if err != nil {
		t.Fatalf("NewMoney: %v", err)
	}
	return money
}

func vatDefinition() formula.Definition {
	return formula.Definition{
		Fields: []formula.Field{
			{ID: "box_01_std_sales", Type: formula.FieldTypeMoney},
			{ID: "box_02_output_vat", Type: formula.FieldTypeMoney},
			{ID: "box_03_input_vat", Type: formula.FieldTypeMoney},
			{ID: "box_04_import_vat", Type: formula.FieldTypeMoney},
			{ID: "box_05_net_tax_due", Type: formula.FieldTypeMoney},
		},
		Computations: []formula.Computation{
			{Target: "box_02_output_vat", Kind: formula.KindMultiplyRate, Inputs: []string{"box_01_std_sales"}, RateTable: "standard"},
			{Target: "box_05_net_tax_due", Kind: formula.KindSubtract, Inputs: []string{"box_02_output_vat", "box_03_input_vat", "box_04_import_vat"}},
		},
		RateTables: map[string]formula.RateTable{
			"standard": {Rows: []formula.RateRow{{From: "2026-01-01", Rate: "10"}}},
		},
	}
}

func TestF1gEvaluatesVATComputationsExactly(t *testing.T) {
	t.Parallel()
	def := vatDefinition()
	computed, err := formula.Evaluate(def, map[string]any{
		"box_01_std_sales":  mustMoney(t, testCurrency, 10000000),
		"box_03_input_vat":  mustMoney(t, testCurrency, 0),
		"box_04_import_vat": mustMoney(t, testCurrency, 0),
	}, "2026-12-01", testPolicy())
	if err != nil {
		t.Fatalf("Evaluate output tax: %v", err)
	}
	assertComputedMoney(t, computed, "box_02_output_vat", 1000000)
	assertComputedMoney(t, computed, "box_05_net_tax_due", 1000000)

	computed, err = formula.Evaluate(def, map[string]any{
		"box_01_std_sales":  mustMoney(t, testCurrency, 15000000),
		"box_03_input_vat":  mustMoney(t, testCurrency, 900000),
		"box_04_import_vat": mustMoney(t, testCurrency, 0),
	}, "2026-12-01", testPolicy())
	if err != nil {
		t.Fatalf("Evaluate net tax: %v", err)
	}
	assertComputedMoney(t, computed, "box_02_output_vat", 1500000)
	assertComputedMoney(t, computed, "box_05_net_tax_due", 600000)
}

func assertComputedMoney(t *testing.T, computed map[string]any, id string, wantMinor int64) {
	t.Helper()
	value, ok := computed[id].(domain.Money)
	if !ok {
		t.Fatalf("%s = %T, want domain.Money", id, computed[id])
	}
	if value.MinorUnits() != wantMinor {
		t.Fatalf("%s minor = %d, want %d", id, value.MinorUnits(), wantMinor)
	}
}

func TestF1gMultiplyRateRoundsOnceHalfUp(t *testing.T) {
	t.Parallel()
	def := formula.Definition{
		Fields: []formula.Field{
			{ID: "amount", Type: formula.FieldTypeMoney},
			{ID: "tax", Type: formula.FieldTypeMoney},
		},
		Computations: []formula.Computation{
			{Target: "tax", Kind: formula.KindMultiplyRate, Inputs: []string{"amount"}, RateTable: "standard"},
		},
		RateTables: map[string]formula.RateTable{
			"standard": {Rows: []formula.RateRow{{From: "2026-01-01", Rate: "12.5"}}},
		},
	}
	for _, tc := range []struct {
		name       string
		inputMinor int64
		wantMinor  int64
	}{
		{name: "positive tie rounds away from zero", inputMinor: 100, wantMinor: 13},
		{name: "negative tie rounds away from zero", inputMinor: -100, wantMinor: -13},
		{name: "fractional minor unit", inputMinor: 5, wantMinor: 1},
		{name: "below half rounds to zero", inputMinor: 3, wantMinor: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			computed, err := formula.Evaluate(def, map[string]any{
				"amount": mustMoney(t, testCurrency, tc.inputMinor),
			}, "2026-01-15", testPolicy())
			if err != nil {
				t.Fatalf("Evaluate: %v", err)
			}
			assertComputedMoney(t, computed, "tax", tc.wantMinor)
		})
	}
}

func TestF1gMultiplyRateUsesTheRowInForceOnTheDay(t *testing.T) {
	t.Parallel()
	def := formula.Definition{
		Fields: []formula.Field{
			{ID: "amount", Type: formula.FieldTypeMoney},
			{ID: "tax", Type: formula.FieldTypeMoney},
		},
		Computations: []formula.Computation{
			{Target: "tax", Kind: formula.KindMultiplyRate, Inputs: []string{"amount"}, RateTable: "standard"},
		},
		RateTables: map[string]formula.RateTable{
			"standard": {Rows: []formula.RateRow{
				{From: "2026-01-01", Until: "2026-07-01", Rate: "10"},
				{From: "2026-07-01", Rate: "20"},
			}},
		},
	}
	for _, tc := range []struct {
		day       string
		wantMinor int64
	}{
		{day: "2026-01-01", wantMinor: 1000},
		{day: "2026-06-30", wantMinor: 1000},
		{day: "2026-07-01", wantMinor: 2000},
	} {
		t.Run(tc.day, func(t *testing.T) {
			t.Parallel()
			computed, err := formula.Evaluate(def, map[string]any{
				"amount": mustMoney(t, testCurrency, 10000),
			}, tc.day, testPolicy())
			if err != nil {
				t.Fatalf("Evaluate on %s: %v", tc.day, err)
			}
			assertComputedMoney(t, computed, "tax", tc.wantMinor)
		})
	}
}

func TestF1gMissingRateRowIsTypedRuleMissingRefusal(t *testing.T) {
	t.Parallel()
	def := vatDefinition()
	def.RateTables["standard"] = formula.RateTable{Rows: []formula.RateRow{{From: "2026-07-01", Rate: "10"}}}
	computed, err := formula.Evaluate(def, map[string]any{
		"box_01_std_sales":  mustMoney(t, testCurrency, 10000000),
		"box_03_input_vat":  mustMoney(t, testCurrency, 0),
		"box_04_import_vat": mustMoney(t, testCurrency, 0),
	}, "2026-06-15", testPolicy())
	assertNoResult(t, computed, err)
	if !errors.Is(err, formula.ErrRuleMissing) {
		t.Fatalf("error %v does not wrap ErrRuleMissing", err)
	}
	var missing *formula.RuleMissingError
	if !errors.As(err, &missing) {
		t.Fatalf("error %T = %v, want *RuleMissingError", err, err)
	}
	if missing.Target != "box_02_output_vat" || missing.Table != "standard" || missing.Day != "2026-06-15" {
		t.Fatalf("missing rate error = %+v", missing)
	}
	if !strings.Contains(err.Error(), "rule_missing") {
		t.Fatalf("error %q does not name rule_missing", err)
	}
	conflict := missing.Conflict()
	if conflict.Reason != domain.ReasonRuleMissing || conflict.Pointer != "/fields/box_02_output_vat" || conflict.Detail == "" {
		t.Fatalf("conflict = %+v", conflict)
	}
}

func TestF1gEvaluationRefusesOverflowAndMixedCurrenciesWithoutResult(t *testing.T) {
	t.Parallel()
	overflowSum := formula.Definition{
		Fields: []formula.Field{
			{ID: "a", Type: formula.FieldTypeMoney},
			{ID: "b", Type: formula.FieldTypeMoney},
			{ID: "total", Type: formula.FieldTypeMoney},
		},
		Computations: []formula.Computation{
			{Target: "total", Kind: formula.KindSum, Inputs: []string{"a", "b"}},
		},
	}
	computed, err := formula.Evaluate(overflowSum, map[string]any{
		"a": mustMoney(t, testCurrency, math.MaxInt64),
		"b": mustMoney(t, testCurrency, 1),
	}, "2026-12-01", testPolicy())
	assertNoResult(t, computed, err)

	overflowMultiply := formula.Definition{
		Fields: []formula.Field{
			{ID: "amount", Type: formula.FieldTypeMoney},
			{ID: "tax", Type: formula.FieldTypeMoney},
		},
		Computations: []formula.Computation{
			{Target: "tax", Kind: formula.KindMultiplyRate, Inputs: []string{"amount"}, RateTable: "high"},
		},
		RateTables: map[string]formula.RateTable{
			"high": {Rows: []formula.RateRow{{From: "2026-01-01", Rate: "1000"}}},
		},
	}
	computed, err = formula.Evaluate(overflowMultiply, map[string]any{
		"amount": mustMoney(t, testCurrency, math.MaxInt64),
	}, "2026-12-01", testPolicy())
	assertNoResult(t, computed, err)

	mixedCurrencies := formula.Definition{
		Fields: []formula.Field{
			{ID: "a", Type: formula.FieldTypeMoney},
			{ID: "b", Type: formula.FieldTypeMoney},
			{ID: "total", Type: formula.FieldTypeMoney},
		},
		Computations: []formula.Computation{
			{Target: "total", Kind: formula.KindSum, Inputs: []string{"a", "b"}},
		},
	}
	computed, err = formula.Evaluate(mixedCurrencies, map[string]any{
		"a": mustMoney(t, testCurrency, 100),
		"b": mustMoney(t, "other", 100),
	}, "2026-12-01", testPolicy())
	assertNoResult(t, computed, err)

	wholeOverflow := formula.Definition{
		Fields: []formula.Field{
			{ID: "a", Type: formula.FieldTypeWholeNumber},
			{ID: "b", Type: formula.FieldTypeWholeNumber},
			{ID: "total", Type: formula.FieldTypeWholeNumber},
		},
		Computations: []formula.Computation{
			{Target: "total", Kind: formula.KindSum, Inputs: []string{"a", "b"}},
		},
	}
	computed, err = formula.Evaluate(wholeOverflow, map[string]any{
		"a": int64(math.MaxInt64),
		"b": int64(1),
	}, "2026-12-01", testPolicy())
	assertNoResult(t, computed, err)
}

func assertNoResult(t *testing.T, computed map[string]any, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("Evaluate = nil error, want refusal")
	}
	if computed != nil {
		t.Fatalf("Evaluate returned %v with refusal %v", computed, err)
	}
}

func TestF1gSumSubtractAndClampOverTypedValues(t *testing.T) {
	t.Parallel()
	def := formula.Definition{
		Fields: []formula.Field{
			{ID: "a", Type: formula.FieldTypeMoney},
			{ID: "b", Type: formula.FieldTypeMoney},
			{ID: "c", Type: formula.FieldTypeMoney},
			{ID: "sum", Type: formula.FieldTypeMoney},
			{ID: "difference", Type: formula.FieldTypeMoney},
			{ID: "floored", Type: formula.FieldTypeMoney},
			{ID: "capped", Type: formula.FieldTypeMoney},
			{ID: "one", Type: formula.FieldTypeWholeNumber},
			{ID: "two", Type: formula.FieldTypeWholeNumber},
			{ID: "whole_sum", Type: formula.FieldTypeWholeNumber},
			{ID: "whole_difference", Type: formula.FieldTypeWholeNumber},
			{ID: "whole_clamped", Type: formula.FieldTypeWholeNumber},
		},
		Computations: []formula.Computation{
			{Target: "sum", Kind: formula.KindSum, Inputs: []string{"a", "b", "c"}},
			{Target: "difference", Kind: formula.KindSubtract, Inputs: []string{"a", "b", "c"}},
			{Target: "floored", Kind: formula.KindClamp, Inputs: []string{"difference"}, Min: "0.00"},
			{Target: "capped", Kind: formula.KindClamp, Inputs: []string{"sum"}, Max: "10.00"},
			{Target: "whole_sum", Kind: formula.KindSum, Inputs: []string{"one", "two"}},
			{Target: "whole_difference", Kind: formula.KindSubtract, Inputs: []string{"two", "one"}},
			{Target: "whole_clamped", Kind: formula.KindClamp, Inputs: []string{"whole_difference"}, Min: "0", Max: "10"},
		},
	}
	computed, err := formula.Evaluate(def, map[string]any{
		"a":   mustMoney(t, testCurrency, 800),
		"b":   mustMoney(t, testCurrency, 500),
		"c":   mustMoney(t, testCurrency, 100),
		"one": int64(2),
		"two": int64(15),
	}, "2026-12-01", testPolicy())
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	assertComputedMoney(t, computed, "sum", 1400)
	assertComputedMoney(t, computed, "difference", 200)
	assertComputedMoney(t, computed, "floored", 200)
	assertComputedMoney(t, computed, "capped", 1000)
	if computed["whole_sum"] != int64(17) || computed["whole_difference"] != int64(13) || computed["whole_clamped"] != int64(10) {
		t.Fatalf("whole computed values = %v", computed)
	}

	computed, err = formula.Evaluate(def, map[string]any{
		"a":   mustMoney(t, testCurrency, 100),
		"b":   mustMoney(t, testCurrency, 500),
		"c":   mustMoney(t, testCurrency, 100),
		"one": int64(20),
		"two": int64(5),
	}, "2026-12-01", testPolicy())
	if err != nil {
		t.Fatalf("Evaluate negative clamp: %v", err)
	}
	assertComputedMoney(t, computed, "difference", -500)
	assertComputedMoney(t, computed, "floored", 0)
	assertComputedMoney(t, computed, "capped", 700)
	if computed["whole_clamped"] != int64(0) {
		t.Fatalf("whole_clamped = %v, want 0", computed["whole_clamped"])
	}
}

func TestF1gEvaluateValidatesEveryFieldType(t *testing.T) {
	t.Parallel()
	def := formula.Definition{
		Fields: []formula.Field{
			{ID: "amount", Type: formula.FieldTypeMoney},
			{ID: "count", Type: formula.FieldTypeWholeNumber},
			{ID: "rate", Type: formula.FieldTypeRate},
			{ID: "day", Type: formula.FieldTypeDate},
			{ID: "note", Type: formula.FieldTypeText},
			{ID: "status", Type: formula.FieldTypeChoice},
			{ID: "flag", Type: formula.FieldTypeBoolean},
		},
	}
	valid := map[string]any{
		"amount": mustMoney(t, testCurrency, 100),
		"count":  int64(3),
		"rate":   domain.Decimal{},
		"day":    "2026-12-01",
		"note":   "text",
		"status": "a",
		"flag":   true,
	}
	rate, err := domain.ParseDecimal("10", 9)
	if err != nil {
		t.Fatalf("ParseDecimal: %v", err)
	}
	valid["rate"] = rate
	computed, err := formula.Evaluate(def, valid, "2026-12-01", testPolicy())
	if err != nil || computed == nil || len(computed) != 0 {
		t.Fatalf("Evaluate valid fields = %v, %v; want empty computed map", computed, err)
	}
	invalid := []struct {
		name  string
		field string
		value any
	}{
		{name: "unknown field", field: "ghost", value: "x"},
		{name: "money wrong type", field: "amount", value: "10.00"},
		{name: "whole number wrong type", field: "count", value: 3},
		{name: "rate wrong type", field: "rate", value: "10"},
		{name: "invalid date", field: "day", value: "2026-02-30"},
		{name: "date wrong type", field: "day", value: int64(1)},
		{name: "text wrong type", field: "note", value: int64(1)},
		{name: "choice wrong type", field: "status", value: 1},
		{name: "boolean wrong type", field: "flag", value: "yes"},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inputs := map[string]any{tc.field: tc.value}
			computed, err := formula.Evaluate(def, inputs, "2026-12-01", testPolicy())
			assertNoResult(t, computed, err)
		})
	}
}

func TestF1gEvaluateRejectsInvalidPoliciesAndDefinitions(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		def    formula.Definition
		policy formula.Policy
		input  map[string]any
	}{
		{
			name:   "missing currency",
			def:    formula.Definition{Fields: []formula.Field{{ID: "a", Type: formula.FieldTypeMoney}}},
			policy: formula.Policy{Scale: 2, Rounding: domain.HalfUp},
		},
		{
			name:   "unsupported scale",
			def:    formula.Definition{Fields: []formula.Field{{ID: "a", Type: formula.FieldTypeMoney}}},
			policy: formula.Policy{Currency: testCurrency, Scale: -1, Rounding: domain.HalfUp},
		},
		{
			name:   "empty field id",
			def:    formula.Definition{Fields: []formula.Field{{Type: formula.FieldTypeMoney}}},
			policy: testPolicy(),
		},
		{
			name: "duplicate field id",
			def: formula.Definition{Fields: []formula.Field{
				{ID: "a", Type: formula.FieldTypeMoney},
				{ID: "a", Type: formula.FieldTypeMoney},
			}},
			policy: testPolicy(),
		},
		{
			name:   "unknown field type",
			def:    formula.Definition{Fields: []formula.Field{{ID: "a", Type: "decimal"}}},
			policy: testPolicy(),
		},
		{
			name: "duplicate input",
			def: formula.Definition{
				Fields:       []formula.Field{{ID: "a", Type: formula.FieldTypeMoney}},
				Computations: []formula.Computation{{Target: "a", Kind: formula.KindSum, Inputs: []string{"a", "a"}}},
			},
			policy: testPolicy(),
		},
		{
			name: "unknown kind",
			def: formula.Definition{
				Fields:       []formula.Field{{ID: "a", Type: formula.FieldTypeMoney}, {ID: "b", Type: formula.FieldTypeMoney}},
				Computations: []formula.Computation{{Target: "b", Kind: "unknown", Inputs: []string{"a"}}},
			},
			policy: testPolicy(),
			input:  map[string]any{},
		},
		{
			name: "sum without inputs",
			def: formula.Definition{
				Fields:       []formula.Field{{ID: "a", Type: formula.FieldTypeMoney}},
				Computations: []formula.Computation{{Target: "a", Kind: formula.KindSum}},
			},
			policy: testPolicy(),
			input:  map[string]any{},
		},
		{
			name: "subtract without inputs",
			def: formula.Definition{
				Fields:       []formula.Field{{ID: "a", Type: formula.FieldTypeMoney}},
				Computations: []formula.Computation{{Target: "a", Kind: formula.KindSubtract}},
			},
			policy: testPolicy(),
			input:  map[string]any{},
		},
		{
			name: "subtract on text",
			def: formula.Definition{
				Fields:       []formula.Field{{ID: "a", Type: formula.FieldTypeText}, {ID: "b", Type: formula.FieldTypeText}},
				Computations: []formula.Computation{{Target: "b", Kind: formula.KindSubtract, Inputs: []string{"a"}}},
			},
			policy: testPolicy(),
			input:  map[string]any{"a": "x"},
		},
		{
			name: "multiply_rate on whole number",
			def: formula.Definition{
				Fields: []formula.Field{{ID: "a", Type: formula.FieldTypeMoney}, {ID: "b", Type: formula.FieldTypeWholeNumber}},
				Computations: []formula.Computation{
					{Target: "b", Kind: formula.KindMultiplyRate, Inputs: []string{"a"}, RateTable: "standard"},
				},
				RateTables: map[string]formula.RateTable{"standard": {Rows: []formula.RateRow{{From: "2026-01-01", Rate: "10"}}}},
			},
			policy: testPolicy(),
			input:  map[string]any{"a": mustMoney(t, testCurrency, 100)},
		},
		{
			name: "multiply_rate without one input",
			def: formula.Definition{
				Fields: []formula.Field{{ID: "a", Type: formula.FieldTypeMoney}, {ID: "b", Type: formula.FieldTypeMoney}},
				Computations: []formula.Computation{
					{Target: "b", Kind: formula.KindMultiplyRate, Inputs: []string{"a", "a"}, RateTable: "standard"},
				},
			},
			policy: testPolicy(),
			input:  map[string]any{"a": mustMoney(t, testCurrency, 100)},
		},
		{
			name: "clamp without inputs",
			def: formula.Definition{
				Fields:       []formula.Field{{ID: "a", Type: formula.FieldTypeMoney}},
				Computations: []formula.Computation{{Target: "a", Kind: formula.KindClamp, Min: "0.00"}},
			},
			policy: testPolicy(),
			input:  map[string]any{},
		},
		{
			name: "clamp without bounds",
			def: formula.Definition{
				Fields: []formula.Field{{ID: "a", Type: formula.FieldTypeMoney}, {ID: "b", Type: formula.FieldTypeMoney}},
				Computations: []formula.Computation{
					{Target: "b", Kind: formula.KindClamp, Inputs: []string{"a"}},
				},
			},
			policy: testPolicy(),
			input:  map[string]any{"a": mustMoney(t, testCurrency, 100)},
		},
		{
			name: "clamp on text",
			def: formula.Definition{
				Fields: []formula.Field{{ID: "a", Type: formula.FieldTypeText}, {ID: "b", Type: formula.FieldTypeText}},
				Computations: []formula.Computation{
					{Target: "b", Kind: formula.KindClamp, Inputs: []string{"a"}, Min: "0.00"},
				},
			},
			policy: testPolicy(),
			input:  map[string]any{"a": "x"},
		},
		{
			name: "clamp invalid bound",
			def: formula.Definition{
				Fields: []formula.Field{{ID: "a", Type: formula.FieldTypeMoney}, {ID: "b", Type: formula.FieldTypeMoney}},
				Computations: []formula.Computation{
					{Target: "b", Kind: formula.KindClamp, Inputs: []string{"a"}, Min: "bad"},
				},
			},
			policy: testPolicy(),
			input:  map[string]any{"a": mustMoney(t, testCurrency, 100)},
		},
		{
			name: "clamp whole invalid bound",
			def: formula.Definition{
				Fields: []formula.Field{{ID: "a", Type: formula.FieldTypeWholeNumber}, {ID: "b", Type: formula.FieldTypeWholeNumber}},
				Computations: []formula.Computation{
					{Target: "b", Kind: formula.KindClamp, Inputs: []string{"a"}, Max: "bad"},
				},
			},
			policy: testPolicy(),
			input:  map[string]any{"a": int64(1)},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			computed, err := formula.Evaluate(tc.def, tc.input, "2026-12-01", tc.policy)
			assertNoResult(t, computed, err)
		})
	}
}

func TestF1gRefusesRateRefusalsAndArithmeticEdges(t *testing.T) {
	t.Parallel()
	rateDef := func(rows []formula.RateRow) formula.Definition {
		return formula.Definition{
			Fields: []formula.Field{
				{ID: "a", Type: formula.FieldTypeMoney},
				{ID: "b", Type: formula.FieldTypeMoney},
			},
			Computations: []formula.Computation{
				{Target: "b", Kind: formula.KindMultiplyRate, Inputs: []string{"a"}, RateTable: "standard"},
			},
			RateTables: map[string]formula.RateTable{"standard": {Rows: rows}},
		}
	}
	cases := []struct {
		name  string
		def   formula.Definition
		day   string
		input map[string]any
	}{
		{
			name:  "invalid rate day",
			def:   rateDef([]formula.RateRow{{From: "2026-01-01", Rate: "10"}}),
			day:   "bad-day",
			input: map[string]any{"a": mustMoney(t, testCurrency, 100)},
		},
		{
			name:  "invalid rate row interval",
			def:   rateDef([]formula.RateRow{{From: "2026-02-01", Until: "2026-01-01", Rate: "10"}}),
			day:   "2026-02-01",
			input: map[string]any{"a": mustMoney(t, testCurrency, 100)},
		},
		{
			name:  "invalid rate value",
			def:   rateDef([]formula.RateRow{{From: "2026-01-01", Rate: "ten"}}),
			day:   "2026-02-01",
			input: map[string]any{"a": mustMoney(t, testCurrency, 100)},
		},
		{
			name: "subtract money underflow",
			def: formula.Definition{
				Fields: []formula.Field{
					{ID: "a", Type: formula.FieldTypeMoney},
					{ID: "b", Type: formula.FieldTypeMoney},
					{ID: "c", Type: formula.FieldTypeMoney},
				},
				Computations: []formula.Computation{
					{Target: "c", Kind: formula.KindSubtract, Inputs: []string{"a", "b"}},
				},
			},
			day: "2026-12-01",
			input: map[string]any{
				"a": mustMoney(t, testCurrency, math.MinInt64),
				"b": mustMoney(t, testCurrency, 1),
			},
		},
		{
			name: "subtract whole underflow",
			def: formula.Definition{
				Fields: []formula.Field{
					{ID: "a", Type: formula.FieldTypeWholeNumber},
					{ID: "b", Type: formula.FieldTypeWholeNumber},
					{ID: "c", Type: formula.FieldTypeWholeNumber},
				},
				Computations: []formula.Computation{
					{Target: "c", Kind: formula.KindSubtract, Inputs: []string{"a", "b"}},
				},
			},
			day:   "2026-12-01",
			input: map[string]any{"a": int64(math.MinInt64), "b": int64(1)},
		},
		{
			name: "whole input wrong type",
			def: formula.Definition{
				Fields: []formula.Field{
					{ID: "a", Type: formula.FieldTypeWholeNumber},
					{ID: "b", Type: formula.FieldTypeWholeNumber},
				},
				Computations: []formula.Computation{
					{Target: "b", Kind: formula.KindSum, Inputs: []string{"a", "a"}},
				},
			},
			day:   "2026-12-01",
			input: map[string]any{"a": int64(1), "b": "wrong"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			computed, err := formula.Evaluate(tc.def, tc.input, tc.day, testPolicy())
			assertNoResult(t, computed, err)
		})
	}
}

func TestF1gRefusesInvalidDefinitionsAndValuesWithoutResult(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		def   formula.Definition
		input map[string]any
		day   string
	}{
		{
			name: "cycle",
			def: formula.Definition{
				Fields: []formula.Field{
					{ID: "a", Type: formula.FieldTypeMoney},
					{ID: "b", Type: formula.FieldTypeMoney},
				},
				Computations: []formula.Computation{
					{Target: "a", Kind: formula.KindSum, Inputs: []string{"b"}},
					{Target: "b", Kind: formula.KindSum, Inputs: []string{"a"}},
				},
			},
			input: map[string]any{},
			day:   "2026-12-01",
		},
		{
			name: "unknown field",
			def: formula.Definition{
				Fields: []formula.Field{{ID: "a", Type: formula.FieldTypeMoney}},
				Computations: []formula.Computation{
					{Target: "a", Kind: formula.KindSum, Inputs: []string{"missing"}},
				},
			},
			input: map[string]any{},
			day:   "2026-12-01",
		},
		{
			name: "kind on wrong type",
			def: formula.Definition{
				Fields: []formula.Field{
					{ID: "a", Type: formula.FieldTypeText},
					{ID: "b", Type: formula.FieldTypeText},
				},
				Computations: []formula.Computation{
					{Target: "b", Kind: formula.KindSum, Inputs: []string{"a"}},
				},
			},
			input: map[string]any{"a": "text"},
			day:   "2026-12-01",
		},
		{
			name: "wrong input type",
			def: formula.Definition{
				Fields: []formula.Field{
					{ID: "a", Type: formula.FieldTypeMoney},
					{ID: "b", Type: formula.FieldTypeMoney},
				},
				Computations: []formula.Computation{
					{Target: "b", Kind: formula.KindSum, Inputs: []string{"a"}},
				},
			},
			input: map[string]any{"a": int64(1)},
			day:   "2026-12-01",
		},
		{
			name: "missing input",
			def: formula.Definition{
				Fields: []formula.Field{
					{ID: "a", Type: formula.FieldTypeMoney},
					{ID: "b", Type: formula.FieldTypeMoney},
				},
				Computations: []formula.Computation{
					{Target: "b", Kind: formula.KindSum, Inputs: []string{"a"}},
				},
			},
			input: map[string]any{},
			day:   "2026-12-01",
		},
		{
			name: "unknown rate table",
			def: formula.Definition{
				Fields: []formula.Field{
					{ID: "a", Type: formula.FieldTypeMoney},
					{ID: "b", Type: formula.FieldTypeMoney},
				},
				Computations: []formula.Computation{
					{Target: "b", Kind: formula.KindMultiplyRate, Inputs: []string{"a"}, RateTable: "missing"},
				},
			},
			input: map[string]any{"a": mustMoney(t, testCurrency, 100)},
			day:   "2026-12-01",
		},
		{
			name: "unsupported rounding",
			def:  vatDefinition(),
			input: map[string]any{
				"box_01_std_sales":  mustMoney(t, testCurrency, 100),
				"box_03_input_vat":  mustMoney(t, testCurrency, 0),
				"box_04_import_vat": mustMoney(t, testCurrency, 0),
			},
			day: "2026-12-01",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			policy := testPolicy()
			if tc.name == "unsupported rounding" {
				policy.Rounding = "floor"
			}
			computed, err := formula.Evaluate(tc.def, tc.input, tc.day, policy)
			assertNoResult(t, computed, err)
		})
	}
}
