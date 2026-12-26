package e2e

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

type journeyLedgerAccount struct {
	Code          string                 `json:"code"`
	Level         int                    `json:"level"`
	Leaf          bool                   `json:"leaf"`
	ManualAllowed bool                   `json:"manual_allowed"`
	GFSCode       string                 `json:"gfs_code"`
	Path          []string               `json:"path"`
	Children      []journeyLedgerAccount `json:"children"`
}

func TestJL31LedgerChart(t *testing.T) {
	t.Parallel()
	db := newTestDatabase(t, "jl31")
	a := startAppWithPack(t, db.url, func(p *countrypack.Pack) {
		// Keep the reference leaves intact and add a branch down to level nine.
		parent := "4000"
		for level := 3; level <= 9; level++ {
			code := fmt.Sprintf("branch%d", level)
			p.Accounting.Chart = append(p.Accounting.Chart, countrypack.ChartAccount{
				Code: code, Parent: parent, Name: "Other income", Level: level,
				Class: "revenue", NormalSide: "credit", GFSCode: "4", Active: true, Leaf: level == 9,
			})
			parent = code
		}
	})
	get := func(t *testing.T, suffix string) httpResult {
		t.Helper()
		return journeyCall(t, a, "ledger chart", http.MethodGet, "/api/v1/ledger-accounts"+suffix, "accounting-a", "")
	}

	t.Run("one letter off in the reference name", func(t *testing.T) {
		t.Parallel()
		hits := journeyDecodeResponse[[]journeyLedgerAccount](t, "search", get(t, "?q=tax+receivble"), http.StatusOK)
		if len(hits) != 1 || hits[0].Code != "1100" || !hits[0].Leaf || !hits[0].ManualAllowed || hits[0].GFSCode != "6208" {
			t.Fatalf("search results = %+v", hits)
		}
	})
	t.Run("level three has its root path and subtree", func(t *testing.T) {
		t.Parallel()
		node := journeyDecodeResponse[journeyLedgerAccount](t, "detail", get(t, "/branch3"), http.StatusOK)
		checkJL31Subtree(t, node)
	})
	t.Run("one character is too short", func(t *testing.T) {
		t.Parallel()
		journeyRequireProblemIssue(t, "short search", get(t, "?q=1"), http.StatusUnprocessableEntity, "/q", "query_too_short")
	})
}

func checkJL31Subtree(t *testing.T, node journeyLedgerAccount) {
	t.Helper()
	if !slices.Equal(node.Path, []string{"0", "4000", "branch3"}) || node.GFSCode != "4" {
		t.Fatalf("detail = %+v", node)
	}
	for level := 3; level < 9; level++ {
		if node.Level != level || node.Leaf || node.ManualAllowed || len(node.Children) != 1 {
			t.Fatalf("level %d = %+v", level, node)
		}
		node = node.Children[0]
	}
	if node.Level != 9 || !node.Leaf || node.Code != "branch9" || len(node.Children) != 0 {
		t.Fatalf("last node = %+v", node)
	}
}
