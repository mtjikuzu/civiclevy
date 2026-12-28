package allocation

import (
	"errors"
	"slices"
	"testing"
)

const (
	income    = "income_tax"
	vat       = "vat"
	dispute   = "dispute"
	extension = "extension"
)

func setOffPolicy() SetOffPolicy {
	return SetOffPolicy{
		AccountOrder:  []string{vat, income},
		ExcludedHolds: []string{dispute},
		WithinAccount: Policy{Tiers: []Tier{DueDate}, ComponentOrder: []string{interest, tax}},
	}
}

func debt(t *testing.T, account, taxType, liability string, minor int64) Component {
	t.Helper()
	return Component{AccountReference: account, TaxType: taxType, LiabilityReference: liability, Code: tax, Open: money(t, minor)}
}

func TestSetOffClearsTwoAccountsAndReturnsNetResidual(t *testing.T) {
	t.Parallel()
	open := []Component{debt(t, "A", income, "L1", 2500_00), debt(t, "B", vat, "L2", 5000_00)}
	got, err := SetOff(open, nil, money(t, 20000_00), setOffPolicy())
	want := []Allocation{
		{AccountReference: "B", LiabilityReference: "L2", Component: tax, Amount: money(t, 5000_00)},
		{AccountReference: "A", LiabilityReference: "L1", Component: tax, Amount: money(t, 2500_00)},
	}
	if err != nil || !slices.Equal(got.Allocations, want) || got.Residual != money(t, 12500_00) {
		t.Fatalf("plan = %+v, %v", got, err)
	}
}

func TestSetOffExhaustsReservedCreditInPackOrder(t *testing.T) {
	t.Parallel()
	open := []Component{debt(t, "A", income, "L1", 15000_00), debt(t, "B", vat, "L2", 15000_00)}
	policy := setOffPolicy()
	for _, first := range []string{"B", "A"} {
		got, err := SetOff(open, nil, money(t, 20000_00), policy)
		if err != nil || len(got.Allocations) != 2 || got.Residual != money(t, 0) {
			t.Fatalf("plan = %+v, %v", got, err)
		}
		a, b := got.Allocations[0], got.Allocations[1]
		if a.AccountReference != first || a.Amount != money(t, 15000_00) || b.AccountReference == first || b.Amount != money(t, 5000_00) {
			t.Fatalf("order %v: %+v", policy.AccountOrder, got)
		}
		slices.Reverse(policy.AccountOrder)
	}
}

func TestSetOffExcludesDisputedDebtRegardlessOfInputOrder(t *testing.T) {
	t.Parallel()
	open := []Component{
		debt(t, "B", vat, "L1", 100), debt(t, "A", vat, "L3", 100),
		debt(t, "C", income, "L4", 100), debt(t, "A", vat, "L2", 100),
	}
	disputed := open[2]
	open[1].DueDate, open[3].DueDate = janStart, "2026-01-02"
	holds := []Hold{
		{LiabilityReference: "L4", Kind: dispute, Reference: "H2"},
		{LiabilityReference: "L3", Kind: extension, Reference: "H3"},
		{LiabilityReference: "L4", Kind: dispute, Reference: "H1"},
	}
	want := []Allocation{
		{AccountReference: "A", LiabilityReference: "L3", Component: tax, Amount: money(t, 100)},
		{AccountReference: "A", LiabilityReference: "L2", Component: tax, Amount: money(t, 100)},
		{AccountReference: "B", LiabilityReference: "L1", Component: tax, Amount: money(t, 100)},
	}
	for range 2 {
		before, priorHolds := slices.Clone(open), slices.Clone(holds)
		got, err := SetOff(open, holds, money(t, 400), setOffPolicy())
		if err != nil || !slices.Equal(got.Allocations, want) || got.Residual != money(t, 100) ||
			len(got.Excluded) != 1 || got.Excluded[0].Component != disputed ||
			!slices.Equal(got.Excluded[0].HoldReferences, []string{"H1", "H2"}) {
			t.Fatalf("plan = %+v, %v", got, err)
		}
		if !slices.Equal(open, before) || !slices.Equal(holds, priorHolds) {
			t.Fatal("set-off mutated inputs")
		}
		slices.Reverse(open)
		slices.Reverse(holds)
	}
}

func TestSetOffListsPolicyExclusionsEvenWhenCreditRunsOut(t *testing.T) {
	t.Parallel()
	policy := setOffPolicy()
	policy.ExcludedHolds = []string{extension}
	first := debt(t, "A", vat, "L1", 100)
	held := debt(t, "B", income, "L2", 100)
	holds := []Hold{
		{LiabilityReference: "L1", Kind: dispute, Reference: "H1"},
		{LiabilityReference: "L2", Kind: extension, Reference: "H2"},
	}
	got, err := SetOff([]Component{held, first}, holds, first.Open, policy)
	if err != nil || len(got.Allocations) != 1 || got.Allocations[0].LiabilityReference != first.LiabilityReference ||
		got.Residual != money(t, 0) || len(got.Excluded) != 1 || got.Excluded[0].Component != held ||
		!slices.Equal(got.Excluded[0].HoldReferences, []string{"H2"}) {
		t.Fatalf("plan = %+v, %v", got, err)
	}
}

func TestSetOffSkipsStatuteBarredDebt(t *testing.T) {
	t.Parallel()
	older := debt(t, "A", vat, "OLD", 100)
	older.DueDate = "2019-02-16"
	newer := debt(t, "A", vat, "NEW", 100)
	newer.DueDate = "2025-02-16"
	for _, tc := range []struct {
		name         string
		skip         bool
		wantRef      string
		wantExcluded bool
	}{
		{"skips older than limitation", true, "NEW", true},
		{"keeps barred debt when default is off", false, "OLD", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			policy := setOffPolicy()
			if tc.skip {
				policy.StatuteBarred = func(c Component) (bool, error) { return c.DueDate == older.DueDate, nil }
			}
			got, err := SetOff([]Component{older, newer}, nil, money(t, 100), policy)
			if err != nil || len(got.Allocations) != 1 || got.Allocations[0].LiabilityReference != tc.wantRef ||
				got.Residual != money(t, 0) || len(got.Excluded) != boolCount(tc.wantExcluded) {
				t.Fatalf("plan = %+v, %v", got, err)
			}
			if tc.wantExcluded && (got.Excluded[0].Component != older || !got.Excluded[0].StatuteBarred || len(got.Excluded[0].HoldReferences) != 0) {
				t.Fatalf("exclusion = %+v", got.Excluded[0])
			}
		})
	}
}

func boolCount(value bool) int {
	if value {
		return 1
	}
	return 0
}

func TestSetOffOrdersDebtsAcrossAccounts(t *testing.T) {
	t.Parallel()
	march := debt(t, "B", vat, "MARCH", 1000_00)
	march.DueDate = "2026-03-25"
	january := debt(t, "A", income, "JANUARY", 1000_00)
	january.DueDate = "2026-01-25"
	for _, tc := range []struct {
		name           string
		oldestDueFirst bool
		credit         int64
		want           []string
		residual       int64
	}{
		{"account order", false, 400_00, []string{"MARCH"}, 0},
		{"oldest due first", true, 400_00, []string{"JANUARY"}, 0},
		{"account order takes both", false, 1500_00, []string{"MARCH", "JANUARY"}, 0},
		{"oldest due first takes both", true, 1500_00, []string{"JANUARY", "MARCH"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			policy := setOffPolicy()
			policy.OldestDueFirst = tc.oldestDueFirst
			got, err := SetOff([]Component{january, march}, nil, money(t, tc.credit), policy)
			refs := make([]string, len(got.Allocations))
			for i, item := range got.Allocations {
				refs[i] = item.LiabilityReference
			}
			if err != nil || !slices.Equal(refs, tc.want) || got.Residual != money(t, tc.residual) {
				t.Fatalf("plan = %+v, %v; want order %v", got, err, tc.want)
			}
		})
	}
}

func TestSetOffReportsStatuteBarError(t *testing.T) {
	t.Parallel()
	c := debt(t, "A", vat, "L1", 100)
	policy := setOffPolicy()
	policy.StatuteBarred = func(Component) (bool, error) { return false, errors.New("bad day") }
	if got, err := SetOff([]Component{c}, nil, money(t, 100), policy); err == nil || len(got.Allocations) != 0 {
		t.Fatalf("statute bar error = %+v, %v", got, err)
	}
}

func TestSetOffRejectsInvalidInputs(t *testing.T) {
	t.Parallel()
	c := debt(t, "A", vat, "L1", 100)
	p := setOffPolicy()
	for _, tc := range []struct {
		name   string
		open   []Component
		credit int64
		order  []string
	}{
		{"negative", nil, -1, p.AccountOrder},
		{"unranked", []Component{c}, 100, []string{income}},
		{"duplicate priority", nil, 100, []string{vat, vat}},
		{"duplicate debt", []Component{c, c}, 100, p.AccountOrder},
	} {
		p.AccountOrder = tc.order
		if got, err := SetOff(tc.open, nil, money(t, tc.credit), p); err == nil || len(got.Allocations) != 0 {
			t.Errorf("%s: got %+v, %v", tc.name, got, err)
		}
	}
}

func planComponent(t *testing.T, account, liability, due, code string, minor int64) Component {
	t.Helper()
	return Component{
		AccountReference: account, LiabilityReference: liability, LiabilityType: planKind,
		TaxType: vat, DueDate: due, Code: code, Open: money(t, minor),
	}
}

func TestSetOffTakesPlanInstalmentsAtTail(t *testing.T) {
	t.Parallel()
	ordinary := debt(t, "A", income, "DEBT", 100_00)
	ordinary.DueDate = "2027-01-25"
	latest := planComponent(t, "A", "P3", "2026-05-01", tax, 20_00)
	middle := planComponent(t, "A", "P2", "2026-04-01", tax, 20_00)
	middleInterest := planComponent(t, "A", "P2", "2026-04-01", interest, 5_00)
	oldest := planComponent(t, "A", "P1", "2026-03-01", tax, 20_00)
	open := []Component{oldest, middle, latest, middleInterest, ordinary}
	for _, tc := range []struct {
		name   string
		credit int64
		want   []Allocation
	}{
		{"ordinary debt first despite later due day", 100_00, []Allocation{
			{AccountReference: "A", LiabilityReference: "DEBT", Component: tax, Amount: money(t, 100_00)},
		}},
		{"latest instalment first with components in pack order", 130_00, []Allocation{
			{AccountReference: "A", LiabilityReference: "DEBT", Component: tax, Amount: money(t, 100_00)},
			{AccountReference: "A", LiabilityReference: "P3", Component: tax, Amount: money(t, 20_00)},
			{AccountReference: "A", LiabilityReference: "P2", Component: interest, Amount: money(t, 5_00)},
			{AccountReference: "A", LiabilityReference: "P2", Component: tax, Amount: money(t, 5_00)},
		}},
		{"older instalments follow newer ones", 165_00, []Allocation{
			{AccountReference: "A", LiabilityReference: "DEBT", Component: tax, Amount: money(t, 100_00)},
			{AccountReference: "A", LiabilityReference: "P3", Component: tax, Amount: money(t, 20_00)},
			{AccountReference: "A", LiabilityReference: "P2", Component: interest, Amount: money(t, 5_00)},
			{AccountReference: "A", LiabilityReference: "P2", Component: tax, Amount: money(t, 20_00)},
			{AccountReference: "A", LiabilityReference: "P1", Component: tax, Amount: money(t, 20_00)},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			policy := setOffPolicy()
			policy.PlanInstalmentsTailFirst = true
			for _, components := range [][]Component{slices.Clone(open), slices.Clone(open)} {
				slices.Reverse(components)
				got, err := SetOff(components, nil, money(t, tc.credit), policy)
				if err != nil || !slices.Equal(got.Allocations, tc.want) || got.Residual != money(t, 0) {
					t.Fatalf("plan = %+v, %v; want %+v", got, err, tc.want)
				}
			}
		})
	}
}

func TestSetOffPlanInstalmentsIgnorePlanHold(t *testing.T) {
	t.Parallel()
	ordinary := debt(t, "A", income, "DEBT", 100)
	instalment := planComponent(t, "A", "P1", "2026-03-01", tax, 100)
	policy := setOffPolicy()
	policy.PlanInstalmentsTailFirst = true
	policy.ExcludedHolds = []string{dispute, planKind}
	holds := []Hold{{LiabilityReference: "P1", Kind: planKind, Reference: "PLAN-1"}}
	got, err := SetOff([]Component{instalment, ordinary}, holds, money(t, 200), policy)
	want := []Allocation{
		{AccountReference: "A", LiabilityReference: "DEBT", Component: tax, Amount: money(t, 100)},
		{AccountReference: "A", LiabilityReference: "P1", Component: tax, Amount: money(t, 100)},
	}
	if err != nil || !slices.Equal(got.Allocations, want) || len(got.Excluded) != 0 || got.Residual != money(t, 0) {
		t.Fatalf("plan = %+v, %v", got, err)
	}
}

func TestSetOffPlanInstalmentsRejectInvalidInputs(t *testing.T) {
	t.Parallel()
	instalment := planComponent(t, "A", "P1", "2026-03-01", tax, 100)
	unranked := planComponent(t, "A", "P1", "2026-03-01", tax, 100)
	unranked.TaxType = "paye"
	for _, tc := range []struct {
		name   string
		open   []Component
		policy func(SetOffPolicy) SetOffPolicy
	}{
		{"unknown component", []Component{
			planComponent(t, "A", "P1", "2026-03-01", "UNKNOWN", 100),
		}, func(p SetOffPolicy) SetOffPolicy { return p }},
		{"unranked tax type", []Component{unranked}, func(p SetOffPolicy) SetOffPolicy { return p }},
		{"duplicate component", []Component{instalment, instalment}, func(p SetOffPolicy) SetOffPolicy { return p }},
		{"statute bar error", []Component{instalment}, func(p SetOffPolicy) SetOffPolicy {
			p.StatuteBarred = func(Component) (bool, error) { return false, errors.New("bad day") }
			return p
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			policy := tc.policy(setOffPolicy())
			policy.PlanInstalmentsTailFirst = true
			if got, err := SetOff(tc.open, nil, money(t, 100), policy); err == nil || len(got.Allocations) != 0 {
				t.Fatalf("got %+v, %v", got, err)
			}
		})
	}
}
