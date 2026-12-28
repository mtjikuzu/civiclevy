package allocation

import (
	"cmp"
	"slices"
	"testing"
)

const (
	planCapitalComponent  = "RPPISTL"
	planInterestComponent = "RPPIN"
)

type planPart struct {
	liability string
	component string
	minor     int64
}

func planInstalmentComponents(t *testing.T) []Component {
	t.Helper()
	due := map[string]string{"INST-1": "2026-03-01", "INST-2": "2026-04-01"}
	parts := []planPart{
		{"INST-1", planCapitalComponent, 1000_00},
		{"INST-1", planInterestComponent, 50_00},
		{"INST-2", planCapitalComponent, 1000_00},
		{"INST-2", planInterestComponent, 50_00},
	}
	open := make([]Component, len(parts))
	for i, part := range parts {
		open[i] = Component{
			LiabilityReference: part.liability, Code: part.component,
			DueDate: due[part.liability], Open: money(t, part.minor),
		}
	}
	return open
}

func projectAllocations(got []Allocation) []planPart {
	parts := make([]planPart, len(got))
	for i, a := range got {
		parts[i] = planPart{a.LiabilityReference, a.Component, a.Amount.MinorUnits()}
	}
	return parts
}

func projectOpen(got []Component) []planPart {
	parts := make([]planPart, len(got))
	for i, c := range got {
		parts[i] = planPart{c.LiabilityReference, c.Code, c.Open.MinorUnits()}
	}
	slices.SortFunc(parts, func(a, b planPart) int {
		return cmp.Or(cmp.Compare(a.liability, b.liability), cmp.Compare(a.component, b.component))
	})
	return parts
}

func TestPlanAllocationOrder(t *testing.T) {
	t.Parallel()
	open := planInstalmentComponents(t)
	for _, tc := range []struct {
		name        string
		lead        string
		credit      int64
		allocations []planPart
		open        []planPart
		remainder   int64
	}{
		{
			name: "principal first settles every capital before interest", lead: planCapitalComponent, credit: 2000_00,
			allocations: []planPart{
				{"INST-1", planCapitalComponent, 1000_00},
				{"INST-2", planCapitalComponent, 1000_00},
			},
			open: []planPart{
				{"INST-1", planInterestComponent, 50_00},
				{"INST-2", planInterestComponent, 50_00},
			},
		},
		{
			name: "oldest instalment first settles one instalment at a time", credit: 2000_00,
			allocations: []planPart{
				{"INST-1", planInterestComponent, 50_00},
				{"INST-1", planCapitalComponent, 1000_00},
				{"INST-2", planInterestComponent, 50_00},
				{"INST-2", planCapitalComponent, 900_00},
			},
			open: []planPart{
				{"INST-2", planCapitalComponent, 100_00},
			},
		},
		{
			name: "principal first stops partway through later capital", lead: planCapitalComponent, credit: 1500_00,
			allocations: []planPart{
				{"INST-1", planCapitalComponent, 1000_00},
				{"INST-2", planCapitalComponent, 500_00},
			},
			open: []planPart{
				{"INST-1", planInterestComponent, 50_00},
				{"INST-2", planInterestComponent, 50_00},
				{"INST-2", planCapitalComponent, 500_00},
			},
		},
		{
			name: "principal first takes interest in due order after capital", lead: planCapitalComponent, credit: 2040_00,
			allocations: []planPart{
				{"INST-1", planCapitalComponent, 1000_00},
				{"INST-2", planCapitalComponent, 1000_00},
				{"INST-1", planInterestComponent, 40_00},
			},
			open: []planPart{
				{"INST-1", planInterestComponent, 10_00},
				{"INST-2", planInterestComponent, 50_00},
			},
		},
		{
			name: "principal first leaves unspent credit", lead: planCapitalComponent, credit: 2200_00,
			allocations: []planPart{
				{"INST-1", planCapitalComponent, 1000_00},
				{"INST-2", planCapitalComponent, 1000_00},
				{"INST-1", planInterestComponent, 50_00},
				{"INST-2", planInterestComponent, 50_00},
			},
			remainder: 100_00,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			policy := Policy{
				Tiers:          []Tier{DueDate},
				ComponentOrder: []string{planInterestComponent, planCapitalComponent},
				LeadComponent:  tc.lead,
			}
			got := allocate(t, open, tc.credit, policy)
			if !slices.Equal(projectAllocations(got.Allocations), tc.allocations) ||
				!slices.Equal(projectOpen(got.Open), tc.open) || got.Remainder != money(t, tc.remainder) {
				t.Fatalf("allocation = %+v, want %+v", got, tc)
			}
		})
	}
}

func TestPlanAllocationRejectsUnrankedLeadComponent(t *testing.T) {
	t.Parallel()
	_, err := Allocate(planInstalmentComponents(t), money(t, 100), Policy{
		Tiers:          []Tier{DueDate},
		ComponentOrder: []string{planInterestComponent},
		LeadComponent:  planCapitalComponent,
	})
	if err == nil {
		t.Fatal("unranked lead component was accepted")
	}
}
