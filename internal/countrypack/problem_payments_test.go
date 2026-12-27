package countrypack

import (
	"errors"
	"strings"
	"testing"
)

const problemPaymentsKey = "problemPayments"

func TestDishonourPenaltyUsesReversalDayAndAmountBand(t *testing.T) {
	const start = "2026-02-01"
	t.Parallel()
	pack, err := loadMutated(t, func(m map[string]any) {
		rows := arr(obj(m, "accounting"), problemPaymentsKey)
		rows[0].(map[string]any)["until"] = start
		obj(m, "accounting")[problemPaymentsKey] = append(rows, map[string]any{"id": "later", "from": start, "value": []any{
			map[string]any{"from": "0", "rate": "0.005", "floor": "0"},
			map[string]any{"from": "100", "rate": "0.025", "floor": "0"},
		}})
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		day        string
		minor      int64
		want, rule string
	}{
		{"2026-01-31", 10000, "25.00", "dishonour"},
		{start, 9999, "0.50", "later"},
		{start, 10000, "2.50", "later"},
		{start, 10020, "2.51", "later"},
	} {
		amount, rule, err := pack.DishonourPenalty(tc.day, tc.minor)
		if err != nil || amount.String() != tc.want || rule != tc.rule {
			t.Errorf("%+v got %s %s, %v", tc, amount, rule, err)
		}
	}
	if _, _, err := pack.DishonourPenalty("2025-12-31", 10000); !errors.Is(err, ErrMissingPolicy) {
		t.Fatal(err)
	}
}

func TestProblemPaymentsRejectInvalidBands(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(map[string]any, map[string]any){
		"gap":         func(r, _ map[string]any) { r["from"] = "2026-01-02" },
		"empty":       func(r, _ map[string]any) { r["value"] = []any{} },
		"leading gap": func(_, b map[string]any) { b["from"] = "1" },
		"duplicate":   func(r, b map[string]any) { r["value"] = []any{b, b} },
		"floor":       func(_, b map[string]any) { b["floor"] = "1.111" },
		"rate":        func(_, b map[string]any) { b["rate"] = "1.01" },
		"missing":     func(_, b map[string]any) { delete(b, "rate") },
	} {
		_, err := loadMutated(t, func(m map[string]any) {
			row := arr(obj(m, "accounting"), problemPaymentsKey)[0].(map[string]any)
			change(row, arr(row, "value")[0].(map[string]any))
		})
		if err == nil || !strings.Contains(err.Error(), "accounting.problemPayments") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
