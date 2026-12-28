package allocation

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// SetOffPolicy applies the pack's tax type priority before the usual
// allocation tiers and component order within each taxpayer account.
// OldestDueFirst takes debts by due day across accounts instead. When
// StatuteBarred is set, debts it rejects are excluded like debts under an
// excluded hold.
type SetOffPolicy struct {
	AccountOrder   []string
	ExcludedHolds  []string
	WithinAccount  Policy
	OldestDueFirst bool
	StatuteBarred  func(Component) (bool, error)
}

// Hold is an active hold on a liability at the planning cutoff.
type Hold struct {
	LiabilityReference string
	Kind               string
	Reference          string
}

// Exclusion records a skipped component once, with all blocking references.
type Exclusion struct {
	Component      Component
	HoldReferences []string
	StatuteBarred  bool
}

// SetOffPlan lists the debts to clear and the unspent part of the reservation.
type SetOffPlan struct {
	Allocations []Allocation
	Excluded    []Exclusion
	Residual    domain.Money
}

// SetOff plans against one taxpayer's collectable balances across all accounts.
// It reports exclusions even after the reservation has been exhausted.
func SetOff(open []Component, holds []Hold, reserved domain.Money, policy SetOffPolicy) (SetOffPlan, error) {
	ordered, err := policy.WithinAccount.order(open, reserved)
	if err != nil {
		return SetOffPlan{}, err
	}
	if err := policy.orderAccounts(ordered); err != nil {
		return SetOffPlan{}, err
	}
	eligible, excluded, err := policy.collectable(ordered, holds)
	if err != nil {
		return SetOffPlan{}, err
	}
	result, err := allocateOrdered(eligible, reserved)
	if err != nil {
		return SetOffPlan{}, err
	}
	return SetOffPlan{Allocations: result.Allocations, Excluded: excluded, Residual: result.Remainder}, nil
}

func (p SetOffPolicy) collectable(ordered []Component, holds []Hold) ([]Component, []Exclusion, error) {
	blocked := p.blockingHolds(holds)
	eligible := make([]Component, 0, len(ordered))
	var excluded []Exclusion
	for _, c := range ordered {
		if c.Open.MinorUnits() == 0 {
			eligible = append(eligible, c)
			continue
		}
		refs := blocked[c.LiabilityReference]
		barred, err := p.isStatuteBarred(c)
		if err != nil {
			return nil, nil, err
		}
		if len(refs) == 0 && !barred {
			eligible = append(eligible, c)
			continue
		}
		excluded = append(excluded, Exclusion{Component: c, HoldReferences: refs, StatuteBarred: barred})
	}
	return eligible, excluded, nil
}

func (p SetOffPolicy) isStatuteBarred(c Component) (bool, error) {
	if p.StatuteBarred == nil {
		return false, nil
	}
	return p.StatuteBarred(c)
}

func (p SetOffPolicy) orderAccounts(ordered []Component) error {
	ranks, err := p.accountRanks(ordered)
	if err != nil {
		return err
	}
	// Preserve the allocation order within each account.
	slices.SortStableFunc(ordered, func(a, b Component) int {
		return cmp.Or(cmp.Compare(ranks[a.TaxType], ranks[b.TaxType]), cmp.Compare(a.AccountReference, b.AccountReference))
	})
	if p.OldestDueFirst {
		slices.SortStableFunc(ordered, func(a, b Component) int { return cmp.Compare(a.DueDate, b.DueDate) })
	}
	return nil
}

func (p SetOffPolicy) accountRanks(ordered []Component) (map[string]int, error) {
	ranks := make(map[string]int, len(p.AccountOrder))
	for i, code := range p.AccountOrder {
		if _, exists := ranks[code]; exists {
			return nil, fmt.Errorf("repeated set-off tax type %q", code)
		}
		ranks[code] = i
	}
	for _, c := range ordered {
		if _, ok := ranks[c.TaxType]; !ok {
			return nil, fmt.Errorf("no set-off priority for tax type %q", c.TaxType)
		}
	}
	return ranks, nil
}

func (p SetOffPolicy) blockingHolds(holds []Hold) map[string][]string {
	blocked := make(map[string][]string)
	for _, h := range holds {
		if slices.Contains(p.ExcludedHolds, h.Kind) {
			blocked[h.LiabilityReference] = append(blocked[h.LiabilityReference], h.Reference)
		}
	}
	for _, refs := range blocked {
		slices.Sort(refs)
	}
	return blocked
}
