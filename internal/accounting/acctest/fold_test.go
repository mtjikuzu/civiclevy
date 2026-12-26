package acctest

import (
	"go/build"
	"maps"
	"math"
	"reflect"
	"strings"
	"testing"
)

const taxComponent = "TAXLB"

func TestFoldTwelveLines(t *testing.T) {
	t.Parallel()
	// Two assessments, interest, a payment, a partial allocation and a
	// transfer between bank accounts. All figures are in minor units.
	got := Fold([]Line{
		{Journal: "J1", LedgerAccount: "1100", Side: Debit, AmountMinor: 10000, Account: "A", Liability: "L1", Component: taxComponent},
		{Journal: "J1", LedgerAccount: "4100", Side: Credit, AmountMinor: 10000},
		{Journal: "J2", LedgerAccount: "1100", Side: Debit, AmountMinor: 3000, Account: "B", Liability: "L2", Component: taxComponent},
		{Journal: "J2", LedgerAccount: "4100", Side: Credit, AmountMinor: 3000},
		{Journal: "J3", LedgerAccount: "1110", Side: Debit, AmountMinor: 250, Account: "A", Liability: "L1", Component: "INTRES"},
		{Journal: "J3", LedgerAccount: "4110", Side: Credit, AmountMinor: 250},
		{Journal: "J4", LedgerAccount: "1010", Side: Debit, AmountMinor: 8000, BankAccount: "collections"},
		{Journal: "J4", LedgerAccount: "2100", Side: Credit, AmountMinor: 8000, Account: "A", Credit: "C1"},
		{Journal: "J5", LedgerAccount: "2100", Side: Debit, AmountMinor: 7000, Account: "A", Credit: "C1"},
		{Journal: "J5", LedgerAccount: "1100", Side: Credit, AmountMinor: 7000, Account: "A", Liability: "L1", Component: taxComponent},
		{Journal: "J6", LedgerAccount: "1020", Side: Debit, AmountMinor: 500, BankAccount: "refunds"},
		{Journal: "J6", LedgerAccount: "1010", Side: Credit, AmountMinor: 500, BankAccount: "collections"},
	})
	checkBalances(t, got.Accounts, map[string]Balance{"A": {17250, 15000}, "B": {3000, 0}})
	checkBalances(t, got.Liabilities, map[LiabilityComponent]Balance{
		{"L1", taxComponent}: {10000, 7000}, {"L1", "INTRES"}: {250, 0}, {"L2", taxComponent}: {3000, 0},
	})
	checkBalances(t, got.Credits, map[string]Balance{"C1": {7000, 8000}})
	checkBalances(t, got.Controls, map[string]Balance{
		"1100": {13000, 7000}, "1110": {250, 0}, "2100": {7000, 8000},
	})
	checkBalances(t, got.Chart, map[string]Balance{
		"1010": {8000, 500}, "1020": {500, 0}, "1100": {13000, 7000}, "1110": {250, 0},
		"2100": {7000, 8000}, "4100": {0, 13000}, "4110": {0, 250},
	})
	if got.Total != (Balance{28750, 28750}) || got.Accounts["A"].Net() != 2250 || got.Credits["C1"].Net() != -1000 {
		t.Errorf("unexpected trial balance or net amounts: %+v", got)
	}
	if len(got.Chains) != 3 || len(got.Chains["A"]) != 4 || len(got.Chains["B"]) != 1 ||
		len(got.Chains[GeneralChain]) != 1 || got.Chains[GeneralChain][0].Journal != "J6" {
		t.Errorf("unexpected chains: %+v", got.Chains)
	}
}

func checkBalances[K comparable](t *testing.T, got, want map[K]Balance) {
	t.Helper()
	if !maps.Equal(got, want) {
		t.Errorf("balances = %v, want %v", got, want)
	}
}

func TestChainLinksIncludeOnlyTheAccountsLines(t *testing.T) {
	t.Parallel()
	lines := []Line{
		{Journal: "first", Account: "A", LedgerAccount: "1100", Side: Debit, AmountMinor: 25},
		{Journal: "first", Account: "B", LedgerAccount: "2100", Side: Credit, AmountMinor: 25},
		{Journal: "next", Account: "B", LedgerAccount: "2100", Side: Debit, AmountMinor: 25},
		{Journal: "next", Account: "A", LedgerAccount: "1100", Side: Credit, AmountMinor: 25},
	}
	before := Fold(lines).Chains
	if !reflect.DeepEqual(before, Fold(lines).Chains) {
		t.Fatal("identical input changed the chains")
	}
	a := before["A"]
	if len(a) != 2 || a[0].Previous != [32]byte{} || a[1].Previous != a[0].Hash || a[1].Revision != 2 {
		t.Fatalf("broken links: %v", a)
	}
	lines[0].Liability = "other"
	after := Fold(lines).Chains
	if after["A"][0].Hash == a[0].Hash || after["A"][1].Hash == a[1].Hash || !reflect.DeepEqual(before["B"], after["B"]) {
		t.Error("change must propagate only through the affected account's chain")
	}
}

func TestFoldRejectsInvalidFigures(t *testing.T) {
	t.Parallel()
	for name, lines := range map[string][]Line{
		"missing side": {{AmountMinor: 1}},
		"negative":     {{Side: Debit, AmountMinor: -1}},
		"overflow":     {{Side: Credit, AmountMinor: math.MaxInt64}, {Side: Credit, AmountMinor: 1}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if recover() == nil {
					t.Error("invalid figures produced a balance")
				}
			}()
			Fold(lines)
		})
	}
}

func TestKitDoesNotImportPostingService(t *testing.T) {
	t.Parallel()
	pkg, err := build.Default.ImportDir(".", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range pkg.Imports {
		if strings.HasPrefix(path, "github.com/mtjikuzu/civiclevy/internal/accounting") {
			t.Errorf("test oracle depends on %s", path)
		}
	}
}
