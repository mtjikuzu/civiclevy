package formula_test

import (
	"errors"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing/formula"
)

func TestF1pEvaluatePinnedReportsRateAndBracketRowsUsed(t *testing.T) {
	t.Parallel()
	def := formula.Definition{
		Fields: []formula.Field{
			{ID: "sales", Type: formula.FieldTypeMoney},
			{ID: "output", Type: formula.FieldTypeMoney},
			{ID: "income", Type: formula.FieldTypeMoney},
			{ID: "tax", Type: formula.FieldTypeMoney},
		},
		Computations: []formula.Computation{
			{Target: "output", Kind: formula.KindMultiplyRate, Inputs: []string{"sales"}, RateTable: "standard"},
			{Target: "tax", Kind: formula.KindBracket, Inputs: []string{"income"}, BracketTable: "bands"},
		},
		RateTables: map[string]formula.RateTable{
			"standard": {Rows: []formula.RateRow{
				{From: "2025-01-01", Until: "2026-01-01", Rate: "5"},
				{From: "2026-01-01", Rate: "10"},
			}},
		},
		BracketTables: map[string]formula.BracketTable{
			"bands": {Rows: []formula.BracketRow{
				{From: "2025-01-01", Until: "2026-01-01", Bands: []formula.BracketBand{
					{UpTo: "50000.00", Rate: "1"}, {Rate: "10"},
				}},
				{From: "2026-01-01", Bands: []formula.BracketBand{
					{UpTo: "50000.00", Rate: "0"}, {Rate: "18"},
				}},
			}},
		},
	}
	policy := formula.Policy{Currency: "example", Scale: 2, Rounding: domain.HalfUp}
	inputs := map[string]any{
		"sales":  mustFormulaMoney(t, policy, 25000000),
		"income": mustFormulaMoney(t, policy, 6000000),
	}
	computed, rules, err := formula.EvaluatePinned(def, inputs, "2026-12-01", policy)
	if err != nil {
		t.Fatalf("EvaluatePinned: %v", err)
	}
	if len(computed) != 2 || len(rules) != 2 {
		t.Fatalf("computed = %v rules = %+v, want two of each", computed, rules)
	}
	rate := rules[0]
	if rate.Table != "standard" || rate.Kind != formula.RuleRowKindRate ||
		rate.Target != "output" || rate.From != "2026-01-01" || rate.Until != "" ||
		rate.Rate != "10" || len(rate.Bands) != 0 {
		t.Fatalf("rate pin = %+v", rate)
	}
	bracket := rules[1]
	if bracket.Table != "bands" || bracket.Kind != formula.RuleRowKindBracket ||
		bracket.Target != "tax" || bracket.From != "2026-01-01" || bracket.Until != "" ||
		bracket.Rate != "" || len(bracket.Bands) != 2 ||
		bracket.Bands[0].UpTo != "50000.00" || bracket.Bands[0].Rate != "0" ||
		bracket.Bands[1].UpTo != "" || bracket.Bands[1].Rate != "18" {
		t.Fatalf("bracket pin = %+v", bracket)
	}

	computed, rules, err = formula.EvaluatePinned(def, inputs, "2024-12-31", policy)
	if err == nil || computed != nil || rules != nil || !errors.Is(err, formula.ErrRuleMissing) {
		t.Fatalf("missing rate = computed %v rules %v err %v, want ErrRuleMissing", computed, rules, err)
	}
}

func mustFormulaMoney(t *testing.T, policy formula.Policy, minor int64) domain.Money {
	t.Helper()
	money, err := domain.NewMoney(policy.Currency, policy.Scale, minor)
	if err != nil {
		t.Fatalf("NewMoney(%d): %v", minor, err)
	}
	return money
}
