package allocation

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// SetOffPolicy applies the pack's tax type priority before the usual
// allocation tiers and component order within each taxpayer account.
type SetOffPolicy struct {
	AccountOrder  []string
	ExcludedHolds []string
	WithinAccount Policy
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

	blocked := policy.blockingHolds(holds)
	var excluded []Exclusion
	eligible := ordered[:0]
	for _, c := range ordered {
		if refs := blocked[c.LiabilityReference]; len(refs) > 0 && c.Open.MinorUnits() > 0 {
			excluded = append(excluded, Exclusion{Component: c, HoldReferences: refs})
			continue
		}
		eligible = append(eligible, c)
	}
	result, err := allocateOrdered(eligible, reserved)
	if err != nil {
		return SetOffPlan{}, err
	}
	return SetOffPlan{Allocations: result.Allocations, Excluded: excluded, Residual: result.Remainder}, nil
}

func (p SetOffPolicy) orderAccounts(ordered []Component) error {
	ranks := make(map[string]int, len(p.AccountOrder))
	for i, code := range p.AccountOrder {
		if _, exists := ranks[code]; exists {
			return fmt.Errorf("repeated set-off tax type %q", code)
		}
		ranks[code] = i
	}
	for _, c := range ordered {
		if _, ok := ranks[c.TaxType]; !ok {
			return fmt.Errorf("no set-off priority for tax type %q", c.TaxType)
		}
	}
	// Preserve the allocation order within each account.
	slices.SortStableFunc(ordered, func(a, b Component) int {
		return cmp.Or(cmp.Compare(ranks[a.TaxType], ranks[b.TaxType]), cmp.Compare(a.AccountReference, b.AccountReference))
	})
	return nil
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
