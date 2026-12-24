package formula_test

import (
	"errors"
	"math"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing/formula"
)

func bracketDefinition() formula.Definition {
	return formula.Definition{
		Fields: []formula.Field{
			{ID: "taxable_income", Type: formula.FieldTypeMoney},
			{ID: "tax_due", Type: formula.FieldTypeMoney},
		},
		Computations: []formula.Computation{
			{Target: "tax_due", Kind: formula.KindBracket, Inputs: []string{"taxable_income"}, BracketTable: "income"},
		},
		BracketTables: map[string]formula.BracketTable{
			"income": {Rows: []formula.BracketRow{{
				From: "2026-01-01",
				Bands: []formula.BracketBand{
					{UpTo: "50000.00", Rate: "0"},
					{UpTo: "150000.00", Rate: "18"},
					{Rate: "30"},
				},
			}}},
		},
	}
}

func evaluateBracket(t *testing.T, def formula.Definition, incomeMinor int64, day string) (map[string]any, error) {
	t.Helper()
	return formula.Evaluate(def, map[string]any{
		"taxable_income": mustMoney(t, testCurrency, incomeMinor),
	}, day, testPolicy())
}

func TestF3hBracketComputesProgressiveTaxExactly(t *testing.T) {
	t.Parallel()
	computed, err := evaluateBracket(t, bracketDefinition(), 20000000, "2026-12-01")
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	assertComputedMoney(t, computed, "tax_due", 3300000)
}

func TestF3hBracketAppliesLowerBandAtInclusiveEdge(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		incomeMinor int64
		wantMinor   int64
	}{
		{name: "zero", incomeMinor: 0, wantMinor: 0},
		{name: "below first edge", incomeMinor: 4999999, wantMinor: 0},
		{name: "on first edge", incomeMinor: 5000000, wantMinor: 0},
		{name: "just above first edge rounds the slice once", incomeMinor: 5000010, wantMinor: 2},
		{name: "on second edge", incomeMinor: 15000000, wantMinor: 1800000},
		{name: "just above second edge", incomeMinor: 15000005, wantMinor: 1800002},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			computed, err := evaluateBracket(t, bracketDefinition(), tc.incomeMinor, "2026-12-01")
			if err != nil {
				t.Fatalf("Evaluate: %v", err)
			}
			assertComputedMoney(t, computed, "tax_due", tc.wantMinor)
		})
	}
}

func TestF3hBracketRoundsEachSliceOnceHalfUp(t *testing.T) {
	t.Parallel()
	def := formula.Definition{
		Fields: []formula.Field{
			{ID: "taxable_income", Type: formula.FieldTypeMoney},
			{ID: "tax_due", Type: formula.FieldTypeMoney},
		},
		Computations: []formula.Computation{
			{Target: "tax_due", Kind: formula.KindBracket, Inputs: []string{"taxable_income"}, BracketTable: "income"},
		},
		BracketTables: map[string]formula.BracketTable{
			"income": {Rows: []formula.BracketRow{{
				From: "2026-01-01",
				Bands: []formula.BracketBand{
					{UpTo: "0.05", Rate: "10"},
					{Rate: "10"},
				},
			}}},
		},
	}
	computed, err := evaluateBracket(t, def, 10, "2026-12-01")
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	assertComputedMoney(t, computed, "tax_due", 2)

	computed, err = evaluateBracket(t, def, -10, "2026-12-01")
	if err != nil {
		t.Fatalf("Evaluate negative income: %v", err)
	}
	assertComputedMoney(t, computed, "tax_due", 0)
}

func TestF3hBracketUsesDatedTableAndMissingRowRefuses(t *testing.T) {
	t.Parallel()
	def := bracketDefinition()
	def.BracketTables["income"] = formula.BracketTable{Rows: []formula.BracketRow{
		{
			From:  "2026-01-01",
			Until: "2027-01-01",
			Bands: []formula.BracketBand{
				{UpTo: "50000.00", Rate: "0"},
				{Rate: "10"},
			},
		},
		{
			From: "2027-01-01",
			Bands: []formula.BracketBand{
				{UpTo: "10000.00", Rate: "0"},
				{Rate: "25"},
			},
		},
	}}
	oldTax, err := evaluateBracket(t, def, 2000000, "2026-12-31")
	if err != nil {
		t.Fatalf("Evaluate old schedule: %v", err)
	}
	assertComputedMoney(t, oldTax, "tax_due", 0)

	newTax, err := evaluateBracket(t, def, 2000000, "2027-01-01")
	if err != nil {
		t.Fatalf("Evaluate new schedule: %v", err)
	}
	assertComputedMoney(t, newTax, "tax_due", 250000)

	computed, err := evaluateBracket(t, def, 2000000, "2025-12-31")
	assertNoResult(t, computed, err)
	if !errors.Is(err, formula.ErrRuleMissing) {
		t.Fatalf("error %v does not wrap ErrRuleMissing", err)
	}
	var missing *formula.RuleMissingError
	if !errors.As(err, &missing) || missing.Table != "income" || missing.Target != "tax_due" ||
		missing.Day != "2025-12-31" || missing.Conflict().Reason != domain.ReasonRuleMissing {
		t.Fatalf("missing bracket error = %+v, %v", missing, err)
	}
}

func TestF3hBracketRefusesInvalidTablesAndValuesWithoutResult(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(*formula.Definition)
		day    string
		money  int64
	}{
		{name: "text target", mutate: func(def *formula.Definition) {
			def.Fields[1].Type = formula.FieldTypeText
		}},
		{name: "two inputs", mutate: func(def *formula.Definition) {
			def.Computations[0].Inputs = []string{"taxable_income", "taxable_income"}
		}},
		{name: "unknown table", mutate: func(def *formula.Definition) {
			def.Computations[0].BracketTable = "missing"
		}},
		{name: "empty table name", mutate: func(def *formula.Definition) {
			def.Computations[0].BracketTable = ""
		}},
		{name: "invalid day", day: "bad-day"},
		{name: "invalid row dates", mutate: func(def *formula.Definition) {
			def.BracketTables["income"].Rows[0].Until = "2025-01-01"
		}},
		{name: "no rows", mutate: func(def *formula.Definition) {
			def.BracketTables["income"] = formula.BracketTable{}
		}},
		{name: "no bands", mutate: func(def *formula.Definition) {
			def.BracketTables["income"].Rows[0].Bands = nil
		}},
		{name: "invalid rate", mutate: func(def *formula.Definition) {
			def.BracketTables["income"].Rows[0].Bands[0].Rate = "ten"
		}},
		{name: "invalid bound", mutate: func(def *formula.Definition) {
			def.BracketTables["income"].Rows[0].Bands[0].UpTo = "1.001"
		}},
		{name: "zero bound", mutate: func(def *formula.Definition) {
			def.BracketTables["income"].Rows[0].Bands[0].UpTo = "0.00"
		}},
		{name: "non-increasing bounds", mutate: func(def *formula.Definition) {
			def.BracketTables["income"].Rows[0].Bands[1].UpTo = "50000.00"
		}},
		{name: "open band before last", mutate: func(def *formula.Definition) {
			def.BracketTables["income"].Rows[0].Bands[0].UpTo = ""
		}},
		{name: "last band bounded", mutate: func(def *formula.Definition) {
			def.BracketTables["income"].Rows[0].Bands[2].UpTo = "300000.00"
		}},
		{name: "rate overflow", mutate: func(def *formula.Definition) {
			def.BracketTables["income"].Rows[0].Bands[2].Rate = "1000"
		}, money: math.MaxInt64},
		{name: "total overflow", mutate: func(def *formula.Definition) {
			def.BracketTables["income"].Rows[0].Bands = []formula.BracketBand{
				{UpTo: "1.00", Rate: "100"},
				{UpTo: "2.00", Rate: "100"},
				{Rate: "1000"},
			}
		}, money: math.MaxInt64},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			def := bracketDefinition()
			if tc.mutate != nil {
				tc.mutate(&def)
			}
			day := tc.day
			if day == "" {
				day = "2026-12-01"
			}
			money := tc.money
			if money == 0 {
				money = 100
			}
			computed, err := evaluateBracket(t, def, money, day)
			assertNoResult(t, computed, err)
		})
	}
}

func TestF3hBracketRefusesUnknownTableAndInvalidInputsFromDefinition(t *testing.T) {
	t.Parallel()
	def := bracketDefinition()
	computed, err := formula.Evaluate(def, map[string]any{
		"taxable_income": "not-money",
	}, "2026-12-01", testPolicy())
	assertNoResult(t, computed, err)
	if !errors.Is(err, formula.ErrInvalidValue) {
		t.Fatalf("error = %v, want invalid value", err)
	}
}
