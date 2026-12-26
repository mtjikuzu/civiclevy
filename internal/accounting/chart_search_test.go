package accounting

import (
	"slices"
	"testing"
)

func TestChartSearchRanksCodesThenExactAndNearWords(t *testing.T) {
	t.Parallel()
	accounts := []ledgerAccount{
		{Code: "B", Name: "Tax credits"},
		{Code: "TAX1", Name: "Receipts"},
		{Code: "A", Name: "Tax charges"},
		{Code: "C", Name: "Tag fees"},
		{Code: "TAX", Name: "Revenue"},
		{Code: "D", Name: "Crédit-paid"},
	}
	for _, tc := range []struct {
		query string
		want  []string
	}{
		{"tax", []string{"TAX", "TAX1", "A", "B", "C"}},
		{"credits TAX", []string{"B"}},
		{"tax credts", []string{"B"}},
		{"tax creditts", []string{"B"}},
		{"creDIt paid", []string{"D"}},
		{"txs", []string{}},
		{"charges paid", []string{}},
		{"AX1", []string{}},
		{"%%", []string{}},
	} {
		hits := searchChart(accounts, tc.query)
		got := make([]string, len(hits))
		for i, hit := range hits {
			got[i] = hit.Code
		}
		if hits == nil || !slices.Equal(got, tc.want) {
			t.Errorf("search %q = %v, want %v", tc.query, got, tc.want)
		}
	}
}
