package formula_test

import (
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack/celguard"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing/formula"
)

func testGuard(t *testing.T, inputs []celguard.Input, name, expression string) celguard.Guard {
	t.Helper()
	compiled, err := celguard.Compile(inputs, []celguard.Guard{{Name: name, Expression: expression}})
	if err != nil {
		t.Fatalf("compile guard %s: %v", name, err)
	}
	return compiled[0]
}

func vatValidationDefinition(rules ...formula.ValidationRule) formula.Definition {
	def := vatDefinition()
	def.Validations = rules
	return def
}

func vatInputs(t *testing.T, sales, output, input, imports, netMinor int64) map[string]any {
	t.Helper()
	return map[string]any{
		"box_01_std_sales":   mustMoney(t, testCurrency, sales),
		"box_02_output_vat":  mustMoney(t, testCurrency, output),
		"box_03_input_vat":   mustMoney(t, testCurrency, input),
		"box_04_import_vat":  mustMoney(t, testCurrency, imports),
		"box_05_net_tax_due": mustMoney(t, testCurrency, netMinor),
	}
}

func assertIssue(t *testing.T, issues []formula.Issue, reason, tier, pointer string) {
	t.Helper()
	if len(issues) != 1 {
		t.Fatalf("issues = %+v, want exactly 1", issues)
	}
	issue := issues[0]
	if issue.Reason != reason || issue.Tier != tier || issue.Pointer != pointer ||
		issue.Detail == "" || issue.Code() != reason {
		t.Fatalf("issue = %+v, want reason %s tier %s pointer %s with detail", issue, reason, tier, pointer)
	}
}

func TestF1hBlockingEqualsComputedReportsOneIssue(t *testing.T) {
	t.Parallel()
	def := vatValidationDefinition(formula.ValidationRule{
		Kind: formula.ValidationEqualsComputed, Tier: formula.TierBlocking,
		Reason: "total_mismatch", Pointer: "/fields/box_05_net_tax_due", Target: "box_05_net_tax_due",
	})
	inputs := vatInputs(t, 15000000, 1500000, 900000, 0, 500000)
	computed, err := formula.Evaluate(def, inputs, "2026-12-01", testPolicy())
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	issues, err := formula.Validate(def, inputs, computed, nil, testPolicy())
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	assertIssue(t, issues, "total_mismatch", formula.TierBlocking, "/fields/box_05_net_tax_due")
}

func TestF1hEqualsComputedHonoursToleranceInMinorUnits(t *testing.T) {
	t.Parallel()
	def := vatValidationDefinition(formula.ValidationRule{
		Kind: formula.ValidationEqualsComputed, Tier: formula.TierBlocking,
		Reason: "total_mismatch", Pointer: "/fields/box_05_net_tax_due", Target: "box_05_net_tax_due", Tolerance: 100,
	})
	for _, tc := range []struct {
		name       string
		netMinor   int64
		wantIssues int
	}{
		{name: "within tolerance", netMinor: 599950, wantIssues: 0},
		{name: "at tolerance", netMinor: 599900, wantIssues: 0},
		{name: "one minor unit beyond", netMinor: 599899, wantIssues: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inputs := vatInputs(t, 15000000, 1500000, 900000, 0, tc.netMinor)
			computed, err := formula.Evaluate(def, inputs, "2026-12-01", testPolicy())
			if err != nil {
				t.Fatalf("Evaluate: %v", err)
			}
			issues, err := formula.Validate(def, inputs, computed, nil, testPolicy())
			if err != nil {
				t.Fatalf("Validate: %v", err)
			}
			if len(issues) != tc.wantIssues {
				t.Fatalf("issues = %+v, want %d", issues, tc.wantIssues)
			}
		})
	}
}

func TestF1hReturnsEveryFailedRuleAcrossThreeTiers(t *testing.T) {
	t.Parallel()
	def := vatValidationDefinition(
		formula.ValidationRule{
			Kind: formula.ValidationEqualsComputed, Tier: formula.TierBlocking,
			Reason: "total_mismatch", Pointer: "/fields/box_05_net_tax_due", Target: "box_05_net_tax_due",
		},
		formula.ValidationRule{
			Kind: formula.ValidationCompare, Tier: formula.TierBlocking,
			Reason: "negative_not_allowed", Pointer: "/fields/box_03_input_vat",
			Left: "box_03_input_vat", Operator: "gte", Value: "0.00",
		},
		formula.ValidationRule{
			Kind: formula.ValidationCompare, Tier: formula.TierWarning,
			Reason: "sales_floor", Pointer: "/fields/box_01_std_sales",
			Left: "box_01_std_sales", Operator: "lte", Value: "100.00",
		},
		formula.ValidationRule{
			Kind: formula.ValidationCompare, Tier: formula.TierPostFiling,
			Reason: "sales_ceiling", Pointer: "/fields/box_01_std_sales",
			Left: "box_01_std_sales", Operator: "gte", Value: "20000000.00",
			Visibility: formula.VisibilityOfficer,
		},
	)
	inputs := vatInputs(t, 15000000, 1500000, -100, 0, 500000)
	computed, err := formula.Evaluate(def, inputs, "2026-12-01", testPolicy())
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	issues, err := formula.Validate(def, inputs, computed, nil, testPolicy())
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if len(issues) != 4 {
		t.Fatalf("issues = %+v, want 4", issues)
	}
	want := []struct {
		reason string
		tier   string
	}{
		{reason: "total_mismatch", tier: formula.TierBlocking},
		{reason: "negative_not_allowed", tier: formula.TierBlocking},
		{reason: "sales_floor", tier: formula.TierWarning},
		{reason: "sales_ceiling", tier: formula.TierPostFiling},
	}
	for i, item := range want {
		if issues[i].Reason != item.reason || issues[i].Tier != item.tier {
			t.Fatalf("issue %d = %+v, want reason %s tier %s", i, issues[i], item.reason, item.tier)
		}
	}
}

func TestF1hGuardSeesMoneyAsWholeMinorUnitsAndReportsWarning(t *testing.T) {
	t.Parallel()
	inputsSchema := []celguard.Input{
		{Name: "box_02_output_vat", Type: "int"},
		{Name: "box_03_input_vat", Type: "int"},
	}
	guard := testGuard(t, inputsSchema, "input_output_ratio_high", "box_03_input_vat * 100 <= box_02_output_vat * 80")
	def := vatValidationDefinition(formula.ValidationRule{
		Kind: formula.ValidationGuard, Tier: formula.TierWarning,
		Reason: "input_output_ratio_high", Pointer: "/fields/box_03_input_vat",
		Name: "input_output_ratio_high", Expression: guard.Expression, Guard: guard,
	})
	clean := vatInputs(t, 25000000, 2500000, 900000, 100000, 1500000)
	computed, err := formula.Evaluate(def, clean, "2026-12-01", testPolicy())
	if err != nil {
		t.Fatalf("Evaluate clean: %v", err)
	}
	issues, err := formula.Validate(def, clean, computed, nil, testPolicy())
	if err != nil || len(issues) != 0 {
		t.Fatalf("Validate clean = %+v, %v; want no issues", issues, err)
	}

	high := vatInputs(t, 10000000, 1000000, 950000, 0, 50000)
	computed, err = formula.Evaluate(def, high, "2026-12-01", testPolicy())
	if err != nil {
		t.Fatalf("Evaluate high: %v", err)
	}
	issues, err = formula.Validate(def, high, computed, nil, testPolicy())
	if err != nil {
		t.Fatalf("Validate high: %v", err)
	}
	assertIssue(t, issues, "input_output_ratio_high", formula.TierWarning, "/fields/box_03_input_vat")
}

func TestF1hGuardSkipsMissingInputsAndUsesComputedFallback(t *testing.T) {
	t.Parallel()
	guard := testGuard(t, []celguard.Input{
		{Name: "box_02_output_vat", Type: "int"},
		{Name: "box_03_input_vat", Type: "int"},
	}, "ratio", "box_03_input_vat * 100 <= box_02_output_vat * 80")
	def := vatValidationDefinition(formula.ValidationRule{
		Kind: formula.ValidationGuard, Tier: formula.TierWarning,
		Reason: "ratio", Pointer: "/fields/box_03_input_vat",
		Name: "ratio", Expression: guard.Expression, Guard: guard,
	})
	partial := map[string]any{
		"box_01_std_sales":  mustMoney(t, testCurrency, 10000000),
		"box_03_input_vat":  mustMoney(t, testCurrency, 950000),
		"box_04_import_vat": mustMoney(t, testCurrency, 0),
	}
	computed, err := formula.Evaluate(def, partial, "2026-12-01", testPolicy())
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	issues, err := formula.Validate(def, partial, computed, nil, testPolicy())
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	assertIssue(t, issues, "ratio", formula.TierWarning, "/fields/box_03_input_vat")

	guardOnly := formula.Definition{Fields: def.Fields, Validations: def.Validations}
	missingInput := map[string]any{"box_02_output_vat": mustMoney(t, testCurrency, 1000000)}
	issues, err = formula.Validate(guardOnly, missingInput, nil, nil, testPolicy())
	if err != nil || len(issues) != 0 {
		t.Fatalf("Validate missing input = %+v, %v; want skipped rule", issues, err)
	}
}

func TestF1hCompareCoversEveryTypedOperand(t *testing.T) {
	t.Parallel()
	def := formula.Definition{
		Fields: []formula.Field{
			{ID: "amount", Type: formula.FieldTypeMoney},
			{ID: "other", Type: formula.FieldTypeMoney},
			{ID: "count", Type: formula.FieldTypeWholeNumber},
			{ID: "rate", Type: formula.FieldTypeRate},
			{ID: "day", Type: formula.FieldTypeDate},
			{ID: "note", Type: formula.FieldTypeText},
			{ID: "flag", Type: formula.FieldTypeBoolean},
		},
		Validations: []formula.ValidationRule{
			{Kind: formula.ValidationCompare, Tier: formula.TierBlocking, Reason: "amount_vs_other", Pointer: "/fields/amount", Left: "amount", Operator: "gt", Right: "other"},
			{Kind: formula.ValidationCompare, Tier: formula.TierBlocking, Reason: "amount_floor", Pointer: "/fields/amount", Left: "amount", Operator: "gte", Value: "0.00"},
			{Kind: formula.ValidationCompare, Tier: formula.TierBlocking, Reason: "count_ne", Pointer: "/fields/count", Left: "count", Operator: "ne", Value: "2"},
			{Kind: formula.ValidationCompare, Tier: formula.TierBlocking, Reason: "rate_ge", Pointer: "/fields/rate", Left: "rate", Operator: "gte", Value: "10"},
			{Kind: formula.ValidationCompare, Tier: formula.TierBlocking, Reason: "day_after", Pointer: "/fields/day", Left: "day", Operator: "gt", Value: "2026-01-01"},
			{Kind: formula.ValidationCompare, Tier: formula.TierBlocking, Reason: "note_eq", Pointer: "/fields/note", Left: "note", Operator: "eq", Value: "ok"},
			{Kind: formula.ValidationCompare, Tier: formula.TierBlocking, Reason: "flag_eq", Pointer: "/fields/flag", Left: "flag", Operator: "eq", Value: "true"},
		},
	}
	rate, err := domain.ParseDecimal("12", 9)
	if err != nil {
		t.Fatalf("ParseDecimal: %v", err)
	}
	inputs := map[string]any{
		"amount": mustMoney(t, testCurrency, 100),
		"other":  mustMoney(t, testCurrency, 50),
		"count":  int64(3),
		"rate":   rate,
		"day":    "2026-12-01",
		"note":   "bad",
		"flag":   false,
	}
	issues, err := formula.Validate(def, inputs, nil, nil, testPolicy())
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if len(issues) != 2 {
		t.Fatalf("issues = %+v, want 2", issues)
	}
	if issues[0].Reason != "note_eq" || issues[1].Reason != "flag_eq" {
		t.Fatalf("issues = %+v, want note_eq then flag_eq", issues)
	}

	inputs["amount"] = mustMoney(t, testCurrency, -100)
	inputs["note"] = "ok"
	inputs["flag"] = true
	inputs["day"] = "2025-12-31"
	inputs["count"] = int64(2)
	issues, err = formula.Validate(def, inputs, nil, nil, testPolicy())
	if err != nil {
		t.Fatalf("Validate failing set: %v", err)
	}
	if len(issues) != 4 {
		t.Fatalf("issues = %+v, want 4", issues)
	}
}

func TestF1hScheduleRulesReportEveryFailedRow(t *testing.T) {
	t.Parallel()
	def := formula.Definition{
		Fields: []formula.Field{
			{ID: "total", Type: formula.FieldTypeMoney},
			{ID: "count", Type: formula.FieldTypeWholeNumber},
		},
		Validations: []formula.ValidationRule{
			{
				Kind: formula.ValidationScheduleSumEqual, Tier: formula.TierBlocking,
				Reason: "schedule_total_mismatch", Pointer: "/fields/total",
				Target: "total", Schedule: "employees", Column: "withheld", Tolerance: 100,
			},
			{
				Kind: formula.ValidationScheduleSumEqual, Tier: formula.TierBlocking,
				Reason: "count_mismatch", Pointer: "/fields/count",
				Target: "count", Schedule: "employees", Column: "count",
			},
			{
				Kind: formula.ValidationRowCompare, Tier: formula.TierBlocking,
				Reason: "row_arithmetic", Pointer: "/schedules/employees/rows/{row}/withheld",
				Schedule: "employees", Left: "withheld", Operator: "lte", Right: "gross",
			},
			{
				Kind: formula.ValidationRowCompare, Tier: formula.TierWarning,
				Reason: "row_floor", Pointer: "/schedules/employees/rows/{row}/gross",
				Schedule: "employees", Left: "gross", Operator: "gte", Value: "10.00",
			},
		},
	}
	inputs := map[string]any{
		"total": mustMoney(t, testCurrency, 12200),
		"count": int64(4),
	}
	schedules := map[string][]map[string]any{
		"employees": {
			{"withheld": mustMoney(t, testCurrency, 5000), "gross": mustMoney(t, testCurrency, 6000), "count": int64(1)},
			{"withheld": mustMoney(t, testCurrency, 7000), "gross": mustMoney(t, testCurrency, 6500), "count": int64(1)},
			{"withheld": mustMoney(t, testCurrency, 5), "gross": mustMoney(t, testCurrency, 5), "count": int64(1)},
		},
	}
	issues, err := formula.Validate(def, inputs, nil, schedules, testPolicy())
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if len(issues) != 4 {
		t.Fatalf("issues = %+v, want 4", issues)
	}
	if issues[0].Reason != "schedule_total_mismatch" || issues[1].Reason != "count_mismatch" ||
		issues[2].Reason != "row_arithmetic" || issues[2].Pointer != "/schedules/employees/rows/2/withheld" ||
		issues[3].Reason != "row_floor" || issues[3].Pointer != "/schedules/employees/rows/3/gross" {
		t.Fatalf("issues = %+v", issues)
	}
}

func TestF1hScheduleWholeNumberToleranceAndErrors(t *testing.T) {
	t.Parallel()
	def := formula.Definition{
		Fields: []formula.Field{{ID: "count", Type: formula.FieldTypeWholeNumber}},
		Validations: []formula.ValidationRule{{
			Kind: formula.ValidationScheduleSumEqual, Tier: formula.TierBlocking,
			Reason: "count_mismatch", Pointer: "/fields/count",
			Target: "count", Schedule: "rows", Column: "n",
		}},
	}
	schedules := map[string][]map[string]any{"rows": {{"n": int64(2)}, {"n": int64(3)}}}
	issues, err := formula.Validate(def, map[string]any{"count": int64(4)}, nil, schedules, testPolicy())
	if err != nil || len(issues) != 1 {
		t.Fatalf("Validate whole mismatch = %+v, %v; want 1 issue", issues, err)
	}
	issues, err = formula.Validate(def, map[string]any{"count": int64(5)}, nil, schedules, testPolicy())
	if err != nil || len(issues) != 0 {
		t.Fatalf("Validate whole match = %+v, %v; want 0 issues", issues, err)
	}
	badRows := map[string][]map[string]any{"rows": {{"n": "not a number"}}}
	if _, err := formula.Validate(def, map[string]any{"count": int64(5)}, nil, badRows, testPolicy()); err == nil {
		t.Fatal("Validate bad schedule cell = nil error, want refusal")
	}
	badRow := formula.Definition{
		Fields: []formula.Field{{ID: "x", Type: formula.FieldTypeMoney}},
		Validations: []formula.ValidationRule{{
			Kind: formula.ValidationRowCompare, Tier: formula.TierBlocking,
			Reason: "row_check", Pointer: "/schedules/s/rows/{row}/x",
			Schedule: "s", Left: "x", Operator: "eq", Value: "0.00",
		}},
	}
	if _, err := formula.Validate(badRow, nil, nil, map[string][]map[string]any{"s": {{"y": mustMoney(t, testCurrency, 0)}}}, testPolicy()); err == nil {
		t.Fatal("Validate missing row cell = nil error, want refusal")
	}
	badRight := def
	badRight.Validations = []formula.ValidationRule{{
		Kind: formula.ValidationRowCompare, Tier: formula.TierBlocking,
		Reason: "row_check", Pointer: "/schedules/s/rows/{row}/x",
		Schedule: "s", Left: "x", Operator: "eq", Right: "y",
	}}
	if _, err := formula.Validate(badRight, nil, nil, map[string][]map[string]any{"s": {{"x": int64(1)}}}, testPolicy()); err == nil {
		t.Fatal("Validate missing right cell = nil error, want refusal")
	}
}

func TestF1hValidateRejectsInvalidDefinitionsAndValues(t *testing.T) {
	t.Parallel()
	base := vatValidationDefinition(formula.ValidationRule{
		Kind: formula.ValidationEqualsComputed, Tier: formula.TierBlocking,
		Reason: "total_mismatch", Pointer: "/fields/box_05_net_tax_due", Target: "box_05_net_tax_due",
	})
	compiledGuard := testGuard(t, []celguard.Input{{Name: "box_03_input_vat", Type: "int"}}, "g", "box_03_input_vat > 0")
	inputs := vatInputs(t, 15000000, 1500000, 900000, 0, 600000)
	validComputed, err := formula.Evaluate(base, inputs, "2026-12-01", testPolicy())
	if err != nil {
		t.Fatalf("Evaluate base: %v", err)
	}
	cases := []struct {
		name  string
		def   formula.Definition
		input map[string]any
		comp  map[string]any
		sched map[string][]map[string]any
	}{
		{name: "unknown tier", def: withRule(base, formula.ValidationRule{Kind: formula.ValidationEqualsComputed, Tier: "info", Reason: "r", Pointer: "/x", Target: "box_05_net_tax_due"})},
		{name: "missing reason", def: withRule(base, formula.ValidationRule{Kind: formula.ValidationEqualsComputed, Tier: formula.TierBlocking, Pointer: "/x", Target: "box_05_net_tax_due"})},
		{name: "missing pointer", def: withRule(base, formula.ValidationRule{Kind: formula.ValidationEqualsComputed, Tier: formula.TierBlocking, Reason: "r", Target: "box_05_net_tax_due"})},
		{name: "repeated reason", def: withRule(base, append(base.Validations, base.Validations[0])...)},
		{name: "unknown kind", def: withRule(base, formula.ValidationRule{Kind: "regex", Tier: formula.TierBlocking, Reason: "r", Pointer: "/x"})},
		{name: "equals wrong target", def: withRule(base, formula.ValidationRule{Kind: formula.ValidationEqualsComputed, Tier: formula.TierBlocking, Reason: "r", Pointer: "/x", Target: "box_03_input_vat"})},
		{name: "equals negative tolerance", def: withRule(base, formula.ValidationRule{Kind: formula.ValidationEqualsComputed, Tier: formula.TierBlocking, Reason: "r", Pointer: "/x", Target: "box_05_net_tax_due", Tolerance: -1})},
		{name: "compare unknown left", def: withRule(base, formula.ValidationRule{Kind: formula.ValidationCompare, Tier: formula.TierBlocking, Reason: "r", Pointer: "/x", Left: "missing", Operator: "eq", Value: "1"})},
		{name: "compare both operands", def: withRule(base, formula.ValidationRule{Kind: formula.ValidationCompare, Tier: formula.TierBlocking, Reason: "r", Pointer: "/x", Left: "box_03_input_vat", Operator: "eq", Right: "box_04_import_vat", Value: "0.00"})},
		{name: "compare no operands", def: withRule(base, formula.ValidationRule{Kind: formula.ValidationCompare, Tier: formula.TierBlocking, Reason: "r", Pointer: "/x", Left: "box_03_input_vat", Operator: "eq"})},
		{name: "compare different fields", def: withRule(base, formula.ValidationRule{Kind: formula.ValidationCompare, Tier: formula.TierBlocking, Reason: "r", Pointer: "/x", Left: "box_03_input_vat", Operator: "eq", Right: "missing"})},
		{name: "compare invalid value", def: withRule(base, formula.ValidationRule{Kind: formula.ValidationCompare, Tier: formula.TierBlocking, Reason: "r", Pointer: "/x", Left: "box_03_input_vat", Operator: "eq", Value: "bad"})},
		{name: "compare bad operator", def: withRule(base, formula.ValidationRule{Kind: formula.ValidationCompare, Tier: formula.TierBlocking, Reason: "r", Pointer: "/x", Left: "box_03_input_vat", Operator: "like", Value: "0.00"})},
		{name: "schedule bad target", def: withRule(base, formula.ValidationRule{Kind: formula.ValidationScheduleSumEqual, Tier: formula.TierBlocking, Reason: "r", Pointer: "/x", Target: "missing", Schedule: "s", Column: "c"})},
		{name: "schedule missing column", def: withRule(base, formula.ValidationRule{Kind: formula.ValidationScheduleSumEqual, Tier: formula.TierBlocking, Reason: "r", Pointer: "/x", Target: "box_05_net_tax_due", Schedule: "s"})},
		{name: "schedule whole tolerance", def: formula.Definition{Fields: []formula.Field{{ID: "n", Type: formula.FieldTypeWholeNumber}}, Validations: []formula.ValidationRule{{Kind: formula.ValidationScheduleSumEqual, Tier: formula.TierBlocking, Reason: "r", Pointer: "/x", Target: "n", Schedule: "s", Column: "c", Tolerance: 1}}}},
		{name: "row missing schedule", def: withRule(base, formula.ValidationRule{Kind: formula.ValidationRowCompare, Tier: formula.TierBlocking, Reason: "r", Pointer: "/x", Left: "a", Operator: "eq", Right: "b"})},
		{name: "row no right", def: withRule(base, formula.ValidationRule{Kind: formula.ValidationRowCompare, Tier: formula.TierBlocking, Reason: "r", Pointer: "/x", Schedule: "s", Left: "a", Operator: "eq"})},
		{name: "row bad operator", def: withRule(base, formula.ValidationRule{Kind: formula.ValidationRowCompare, Tier: formula.TierBlocking, Reason: "r", Pointer: "/x", Schedule: "s", Left: "a", Operator: "like", Right: "b"})},
		{name: "guard uncompiled", def: withRule(base, formula.ValidationRule{Kind: formula.ValidationGuard, Tier: formula.TierBlocking, Reason: "r", Pointer: "/x", Name: "g", Expression: "true"})},
		{name: "guard missing name", def: withRule(base, formula.ValidationRule{Kind: formula.ValidationGuard, Tier: formula.TierBlocking, Reason: "r", Pointer: "/x", Expression: compiledGuard.Expression, Guard: compiledGuard})},
		{name: "guard missing expression", def: withRule(base, formula.ValidationRule{Kind: formula.ValidationGuard, Tier: formula.TierBlocking, Reason: "r", Pointer: "/x", Name: "g", Guard: compiledGuard})},
		{name: "equals missing computed", def: base, input: inputs, comp: map[string]any{}},
		{name: "equals declared not money", def: base, input: map[string]any{"box_05_net_tax_due": "x"}, comp: validComputed},
		{name: "equals computed not money", def: base, input: inputs, comp: map[string]any{"box_05_net_tax_due": int64(1)}},
		{name: "equals wrong currency", def: base, input: map[string]any{"box_05_net_tax_due": mustMoney(t, "other", 1)}, comp: validComputed},
		{name: "compare runtime type mismatch", def: withRule(base, formula.ValidationRule{Kind: formula.ValidationCompare, Tier: formula.TierBlocking, Reason: "r", Pointer: "/x", Left: "box_03_input_vat", Operator: "eq", Right: "box_04_import_vat"}), input: map[string]any{"box_03_input_vat": mustMoney(t, testCurrency, 1), "box_04_import_vat": int64(1)}, comp: map[string]any{}},
		{name: "guard wrong value", def: withRule(base, formula.ValidationRule{Kind: formula.ValidationGuard, Tier: formula.TierBlocking, Reason: "r", Pointer: "/x", Name: "g", Expression: compiledGuard.Expression, Guard: compiledGuard}), input: map[string]any{"box_03_input_vat": int64(1)}, comp: map[string]any{}},
		{name: "schedule overflow", def: formula.Definition{Fields: []formula.Field{{ID: "n", Type: formula.FieldTypeWholeNumber}}, Validations: []formula.ValidationRule{{Kind: formula.ValidationScheduleSumEqual, Tier: formula.TierBlocking, Reason: "r", Pointer: "/x", Target: "n", Schedule: "s", Column: "c"}}}, input: map[string]any{"n": int64(1)}, sched: map[string][]map[string]any{"s": {{"c": int64(9223372036854775807)}, {"c": int64(1)}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			input := tc.input
			if input == nil {
				input = inputs
			}
			computed := tc.comp
			if computed == nil {
				computed = validComputed
			}
			if _, err := formula.Validate(tc.def, input, computed, tc.sched, testPolicy()); err == nil {
				t.Fatal("Validate invalid definition or value = nil error, want refusal")
			}
		})
	}
}

func withRule(base formula.Definition, rules ...formula.ValidationRule) formula.Definition {
	base.Validations = rules
	return base
}

func TestF1hValidateSkipsRulesWithMissingFields(t *testing.T) {
	t.Parallel()
	def := vatValidationDefinition(
		formula.ValidationRule{
			Kind: formula.ValidationEqualsComputed, Tier: formula.TierBlocking,
			Reason: "total_mismatch", Pointer: "/fields/box_05_net_tax_due", Target: "box_05_net_tax_due",
		},
		formula.ValidationRule{
			Kind: formula.ValidationCompare, Tier: formula.TierBlocking,
			Reason: "ratio", Pointer: "/fields/box_03_input_vat",
			Left: "box_03_input_vat", Operator: "gte", Value: "0.00",
		},
	)
	inputs := map[string]any{
		"box_01_std_sales":  mustMoney(t, testCurrency, 10000000),
		"box_03_input_vat":  mustMoney(t, testCurrency, 0),
		"box_04_import_vat": mustMoney(t, testCurrency, 0),
	}
	computed, err := formula.Evaluate(def, inputs, "2026-12-01", testPolicy())
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	issues, err := formula.Validate(def, inputs, computed, nil, testPolicy())
	if err != nil || len(issues) != 0 {
		t.Fatalf("Validate = %+v, %v; want no issues", issues, err)
	}
	if _, err := formula.Validate(def, map[string]any{"ghost": "x"}, computed, nil, testPolicy()); err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Fatalf("Validate unknown field error = %v, want unknown field", err)
	}
}
