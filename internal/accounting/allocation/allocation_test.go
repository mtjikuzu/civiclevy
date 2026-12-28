package allocation

import (
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	returnType = "return"
	janStart   = "2026-01-01"
	tax        = "TAXLB"
	penalty    = "LPPEN"
	interest   = "INTRES"
)

func money(t *testing.T, minor int64) domain.Money {
	t.Helper()
	m, err := domain.NewMoney("XXX", 2, minor)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func allocate(t *testing.T, open []Component, credit int64, policy Policy) Result {
	t.Helper()
	got, err := Allocate(open, money(t, credit), policy)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestPartialAllocationKeepsOriginalDueDateAndTaxBalance(t *testing.T) {
	t.Parallel()
	component := func(code string, amount int64) Component {
		return Component{
			LiabilityReference: "L1", LiabilityType: returnType, TaxType: "VAT",
			PeriodStart: janStart, PeriodEnd: "2026-01-31", DueDate: "2026-02-20",
			Code: code, Open: money(t, amount),
		}
	}
	open := []Component{component(tax, 1000_00), component(penalty, 300_00), component(interest, 400_00)}
	before := slices.Clone(open)
	got := allocate(t, open, 1500_00, Policy{ComponentOrder: []string{interest, penalty, tax}})
	want := []Allocation{
		{LiabilityReference: "L1", Component: interest, Amount: money(t, 400_00)},
		{LiabilityReference: "L1", Component: penalty, Amount: money(t, 300_00)},
		{LiabilityReference: "L1", Component: tax, Amount: money(t, 800_00)},
	}
	if !slices.Equal(got.Allocations, want) || got.Remainder != money(t, 0) ||
		!slices.Equal(got.Open, []Component{component(tax, 200_00)}) {
		t.Fatalf("partial allocation = %+v", got)
	}
	if !slices.Equal(open, before) {
		t.Fatal("allocation changed the caller's components")
	}
}

func TestEarlierDueDateClearsBeforeEarlierPeriod(t *testing.T) {
	t.Parallel()
	later := Component{LiabilityReference: "A", Code: interest, Open: money(t, 100),
		PeriodStart: janStart, PeriodEnd: "2026-01-31", DueDate: "2026-04-10"}
	earlier := Component{LiabilityReference: "B", Code: tax, Open: money(t, 100),
		PeriodStart: "2026-02-01", PeriodEnd: "2026-02-28", DueDate: "2026-03-10"}
	policy := Policy{Tiers: []Tier{DueDate}, ComponentOrder: []string{interest, tax}}
	got := allocate(t, []Component{later, earlier}, 100, policy)
	want := Allocation{LiabilityReference: "B", Component: tax, Amount: earlier.Open}
	if !slices.Equal(got.Allocations, []Allocation{want}) || !slices.Equal(got.Open, []Component{later}) {
		t.Fatalf("due date priority = %+v", got)
	}
}

func TestTiersBreakTiesInPolicyOrder(t *testing.T) {
	t.Parallel()
	row := func(ref, liability, kind, start, end string) Component {
		return Component{LiabilityReference: ref, LiabilityType: liability, TaxType: kind,
			PeriodStart: start, PeriodEnd: end, Code: tax, Open: money(t, 1)}
	}
	const feb, mar = "2026-02-01", "2026-03-01"
	open := []Component{
		row("A", returnType, "B", janStart, feb),
		row("B", returnType, "A", feb, mar),
		row("C", returnType, "A", janStart, mar),
		row("D", returnType, "A", janStart, feb),
		row("E", "fee", "B", feb, mar),
	}
	for _, tc := range []struct {
		tiers []Tier
		want  string
	}{
		{[]Tier{LiabilityType, TaxType, Period}, "EDCBA"},
		{[]Tier{Period, TaxType, LiabilityType}, "DACBE"},
	} {
		got := allocate(t, open, 7, Policy{Tiers: tc.tiers, ComponentOrder: []string{tax}})
		var order string
		for _, a := range got.Allocations {
			order += a.LiabilityReference
		}
		if order != tc.want || len(got.Open) != 0 || got.Remainder != money(t, 2) {
			t.Errorf("tiers %v: order %q, result %+v", tc.tiers, order, got)
		}
	}
}

func TestAllocationConservesCreditAndOpenAmountsUnderPermutation(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(34, 6))
	for range 250 {
		policy := Policy{Tiers: []Tier{LiabilityType, TaxType, DueDate, Period}, ComponentOrder: []string{tax, penalty, interest}}
		rng.Shuffle(len(policy.Tiers), func(i, j int) { policy.Tiers[i], policy.Tiers[j] = policy.Tiers[j], policy.Tiers[i] })
		policy.Tiers = policy.Tiers[:rng.IntN(len(policy.Tiers)+1)]
		rng.Shuffle(len(policy.ComponentOrder), func(i, j int) {
			policy.ComponentOrder[i], policy.ComponentOrder[j] = policy.ComponentOrder[j], policy.ComponentOrder[i]
		})
		open := make([]Component, rng.IntN(20))
		for i := range open {
			open[i] = Component{
				LiabilityReference: fmt.Sprint(i), LiabilityType: fmt.Sprint(rng.IntN(2)), TaxType: fmt.Sprint(rng.IntN(3)),
				DueDate: fmt.Sprintf("2026-03-%02d", 1+rng.IntN(2)), PeriodStart: janStart,
				PeriodEnd: fmt.Sprintf("2026-02-%02d", 1+rng.IntN(2)), Code: policy.ComponentOrder[rng.IntN(len(policy.ComponentOrder))],
				Open: money(t, rng.Int64N(100)),
			}
		}
		credit := rng.Int64N(int64(len(open)*100 + 1))
		got := allocate(t, open, credit, policy)
		checkBalances(t, open, credit, got)
		rng.Shuffle(len(open), func(i, j int) { open[i], open[j] = open[j], open[i] })
		again := allocate(t, open, credit, policy)
		if !slices.Equal(got.Allocations, again.Allocations) || !slices.Equal(got.Open, again.Open) {
			t.Fatalf("permutation changed allocation: %+v vs %+v", got, again)
		}
	}
}

func checkBalances(t *testing.T, open []Component, credit int64, got Result) {
	t.Helper()
	left := make(map[string]Component)
	for _, c := range open {
		left[c.LiabilityReference] = c
	}
	for _, a := range got.Allocations {
		c := left[a.LiabilityReference]
		amount := a.Amount.MinorUnits()
		if c.Code != a.Component || amount <= 0 || amount > credit || amount > c.Open.MinorUnits() {
			t.Fatalf("invalid allocation %+v against %+v with %d credit", a, c, credit)
		}
		credit -= amount
		c.Open = money(t, c.Open.MinorUnits()-amount)
		left[a.LiabilityReference] = c
	}
	if got.Remainder != money(t, credit) || credit > 0 && len(got.Open) > 0 {
		t.Fatalf("unspent credit = %d, result %+v", credit, got)
	}
	for _, c := range got.Open {
		if c != left[c.LiabilityReference] || c.Open.MinorUnits() <= 0 {
			t.Fatalf("invalid residual %+v", c)
		}
		delete(left, c.LiabilityReference)
	}
	for _, c := range left {
		if c.Open.MinorUnits() != 0 {
			t.Fatalf("missing residual %+v", c)
		}
	}
}

func TestAllocationDoesNotSumDebtsBeyondMoneyRange(t *testing.T) {
	t.Parallel()
	open := []Component{
		{LiabilityReference: "B", Code: tax, Open: money(t, math.MaxInt64)},
		{LiabilityReference: "A", Code: tax, Open: money(t, 1)},
	}
	got := allocate(t, open, math.MaxInt64, Policy{ComponentOrder: []string{tax}})
	checkBalances(t, open, math.MaxInt64, got)
	if len(got.Open) != 1 || got.Open[0].LiabilityReference != "B" || got.Open[0].Open != money(t, 1) {
		t.Fatalf("residual = %+v", got.Open)
	}
}

func TestRejectsAmbiguousOrInvalidInputsBeforeApplyingCredit(t *testing.T) {
	t.Parallel()
	unit := money(t, 1)
	other, err := domain.NewMoney("YYY", 2, 1)
	if err != nil {
		t.Fatal(err)
	}
	c := Component{LiabilityReference: "A", Code: tax, Open: unit}
	policy := Policy{ComponentOrder: []string{tax}}
	for _, tc := range []struct {
		name   string
		open   []Component
		credit domain.Money
		policy Policy
	}{
		{"negative credit", nil, money(t, -1), policy},
		{"missing currency", nil, domain.Money{}, policy},
		{"negative balance", []Component{{Code: tax, Open: money(t, -1)}}, unit, policy},
		{"mixed currencies", []Component{c, {LiabilityReference: "B", Code: tax, Open: other}}, unit, policy},
		{"duplicate balance", []Component{c, c}, unit, policy},
		{"unranked component", []Component{c}, unit, Policy{}},
		{"repeated component", nil, unit, Policy{ComponentOrder: []string{tax, tax}}},
		{"unknown tier", nil, unit, Policy{Tiers: []Tier{"oldest"}}},
		{"repeated tier", nil, unit, Policy{Tiers: []Tier{DueDate, DueDate}}},
		{"unranked lead component", nil, unit, Policy{ComponentOrder: []string{tax}, LeadComponent: penalty}},
	} {
		if got, err := Allocate(tc.open, tc.credit, tc.policy); err == nil || len(got.Allocations) != 0 {
			t.Errorf("%s: got %+v, %v", tc.name, got, err)
		}
	}
}

func TestEarmarkClearsTargetFirstThenOrdinaryPolicy(t *testing.T) {
	t.Parallel()
	policy := Policy{Tiers: []Tier{DueDate}, ComponentOrder: []string{interest, tax}}
	jan := Component{LiabilityReference: "JAN", Code: tax, DueDate: "2026-02-25",
		PeriodStart: "2026-01-01", PeriodEnd: "2026-02-01", Open: money(t, 300)}
	marTax := Component{LiabilityReference: "MAR", Code: tax, DueDate: "2026-04-25",
		PeriodStart: "2026-03-01", PeriodEnd: "2026-04-01", Open: money(t, 100)}
	marInterest := Component{LiabilityReference: "MAR", Code: interest, DueDate: "2026-04-25",
		PeriodStart: "2026-03-01", PeriodEnd: "2026-04-01", Open: money(t, 50)}
	open := []Component{jan, marTax, marInterest}
	got, err := AllocateEarmarked(open, money(t, 400), policy,
		Earmark{PeriodStart: "2026-03-01", PeriodEnd: "2026-04-01"})
	if err != nil {
		t.Fatal(err)
	}
	want := []Allocation{
		{LiabilityReference: "MAR", Component: interest, Amount: money(t, 50)},
		{LiabilityReference: "MAR", Component: tax, Amount: money(t, 100)},
		{LiabilityReference: "JAN", Component: tax, Amount: money(t, 250)},
	}
	if !slices.Equal(got.Allocations, want) || got.Remainder != money(t, 0) ||
		!slices.Equal(got.Open, []Component{{LiabilityReference: "JAN", Code: tax, DueDate: "2026-02-25",
			PeriodStart: "2026-01-01", PeriodEnd: "2026-02-01", Open: money(t, 50)}}) {
		t.Fatalf("earmarked allocation = %+v", got)
	}
	byLiability, err := AllocateEarmarked(open, money(t, 50), policy, Earmark{LiabilityReference: "MAR"})
	if err != nil || len(byLiability.Allocations) != 1 ||
		byLiability.Allocations[0] != (Allocation{LiabilityReference: "MAR", Component: interest, Amount: money(t, 50)}) {
		t.Fatalf("liability earmark = %+v, %v", byLiability, err)
	}
	missing, err := AllocateEarmarked(open, money(t, 100), policy, Earmark{LiabilityReference: "NONE"})
	ordinary := allocate(t, open, 100, policy)
	if err != nil || !slices.Equal(missing.Allocations, ordinary.Allocations) || !slices.Equal(missing.Open, ordinary.Open) {
		t.Fatalf("missing earmark = %+v, ordinary = %+v, %v", missing, ordinary, err)
	}
}

func TestTaxFirstPolicyAndZeroCredit(t *testing.T) {
	t.Parallel()
	principal := Component{LiabilityReference: "A", Code: tax, Open: money(t, 100)}
	charge := Component{LiabilityReference: "A", Code: interest, Open: money(t, 50)}
	open := []Component{charge, principal}
	policy := Policy{ComponentOrder: []string{tax, interest}}
	zero := allocate(t, open, 0, policy)
	if len(zero.Allocations) != 0 || !slices.Equal(zero.Open, []Component{principal, charge}) || zero.Remainder != money(t, 0) {
		t.Fatalf("zero credit = %+v", zero)
	}
	got := allocate(t, open, 100, policy)
	want := Allocation{LiabilityReference: "A", Component: tax, Amount: principal.Open}
	if !slices.Equal(got.Allocations, []Allocation{want}) || !slices.Equal(got.Open, []Component{charge}) {
		t.Fatalf("tax first = %+v", got)
	}
}
