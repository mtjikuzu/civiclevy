// Package allocation applies credit to open liability components without posting it.
package allocation

import (
	"cmp"
	"errors"
	"fmt"
	"slices"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Tier is an ascending sort key applied before component priority.
type Tier string

// Supported allocation tiers. Period orders by start day, then end day.
const (
	LiabilityType Tier = "liability_type"
	TaxType       Tier = "tax_type"
	DueDate       Tier = "due_date"
	Period        Tier = "period"
)

// Policy lists the tiers and component codes in decreasing priority.
// LeadComponent, when set, is settled across every liability in tier order
// before any other component.
type Policy struct {
	Tiers          []Tier
	ComponentOrder []string
	LeadComponent  string
}

// Component is one balance per liability reference and component code.
// Dates are statutory days in YYYY-MM-DD format.
type Component struct {
	AccountReference   string
	LiabilityReference string
	LiabilityType      string
	TaxType            string
	DueDate            string
	PeriodStart        string
	PeriodEnd          string
	Code               string
	Open               domain.Money
}

// Earmark names the liability or period a credit clears first.
type Earmark struct {
	LiabilityReference string
	PeriodStart        string
	PeriodEnd          string
}

func (e Earmark) matches(c Component) bool {
	if e.LiabilityReference != "" {
		return c.LiabilityReference == e.LiabilityReference
	}
	return e.PeriodStart != "" && c.PeriodStart == e.PeriodStart && c.PeriodEnd == e.PeriodEnd
}

// Allocation spends a positive amount on one component.
type Allocation struct {
	AccountReference   string
	LiabilityReference string
	Component          string
	Amount             domain.Money
}

// Result contains the ordered payments, remaining balances and unspent credit.
type Result struct {
	Allocations []Allocation
	Open        []Component
	Remainder   domain.Money
}

// Allocate applies the tiers in order, then component priority, then liability
// reference so that ties are independent of the order in which rows were read.
// Neither the input balances nor the policy are changed.
func Allocate(open []Component, credit domain.Money, policy Policy) (Result, error) {
	ordered, err := policy.order(open, credit)
	if err != nil {
		return Result{}, err
	}
	return allocateOrdered(ordered, credit)
}

// AllocateEarmarked clears the components matching the earmark first in
// component order, then applies the ordinary policy to the rest.
func AllocateEarmarked(open []Component, credit domain.Money, policy Policy, earmark Earmark) (Result, error) {
	ranks, err := policy.validate(open, credit)
	if err != nil {
		return Result{}, err
	}
	var matched, rest []Component
	for _, c := range open {
		if earmark.matches(c) {
			matched = append(matched, c)
		} else {
			rest = append(rest, c)
		}
	}
	policy.sortComponents(matched, ranks, true)
	policy.sortComponents(rest, ranks, false)
	return allocateOrdered(append(matched, rest...), credit)
}

func allocateOrdered(ordered []Component, credit domain.Money) (Result, error) {
	result := Result{Remainder: credit}
	for _, c := range ordered {
		if c.Open.MinorUnits() == 0 {
			continue
		}
		if result.Remainder.MinorUnits() > 0 {
			if err := result.apply(&c); err != nil {
				return Result{}, err
			}
		}
		if c.Open.MinorUnits() > 0 {
			result.Open = append(result.Open, c)
		}
	}
	return result, nil
}

func (policy Policy) validate(open []Component, credit domain.Money) (map[string]int, error) {
	if credit.MinorUnits() < 0 || credit == (domain.Money{}) {
		return nil, errors.New("invalid allocation credit")
	}
	ranks, err := policy.ranks()
	if err != nil {
		return nil, err
	}
	if err := validateBalances(open, credit, ranks); err != nil {
		return nil, err
	}
	return ranks, nil
}

func (policy Policy) order(open []Component, credit domain.Money) ([]Component, error) {
	ranks, err := policy.validate(open, credit)
	if err != nil {
		return nil, err
	}
	ordered := slices.Clone(open)
	policy.sortComponents(ordered, ranks, false)
	return ordered, nil
}

func (policy Policy) sortComponents(ordered []Component, ranks map[string]int, componentFirst bool) {
	slices.SortFunc(ordered, func(a, b Component) int {
		if order := policy.compareLead(a, b); order != 0 {
			return order
		}
		if componentFirst {
			if order := cmp.Compare(ranks[a.Code], ranks[b.Code]); order != 0 {
				return order
			}
		}
		for _, tier := range policy.Tiers {
			if order := tier.compare(a, b); order != 0 {
				return order
			}
		}
		return cmp.Or(cmp.Compare(ranks[a.Code], ranks[b.Code]), cmp.Compare(a.LiabilityReference, b.LiabilityReference))
	})
}

// Subtract one balance at a time. The total debt may exceed the money range.
func (r *Result) apply(c *Component) error {
	amount := c.Open
	if r.Remainder.MinorUnits() < amount.MinorUnits() {
		amount = r.Remainder
	}
	var err error
	r.Remainder, err = r.Remainder.Sub(amount)
	if err != nil {
		return err
	}
	c.Open, err = c.Open.Sub(amount)
	if err != nil {
		return err
	}
	r.Allocations = append(r.Allocations, Allocation{
		AccountReference: c.AccountReference, LiabilityReference: c.LiabilityReference,
		Component: c.Code, Amount: amount,
	})
	return nil
}

func validateBalances(open []Component, credit domain.Money, ranks map[string]int) error {
	seen := make(map[[2]string]bool, len(open))
	for _, c := range open {
		if _, ok := ranks[c.Code]; !ok {
			return fmt.Errorf("no allocation priority for component %q", c.Code)
		}
		key := [2]string{c.LiabilityReference, c.Code}
		if seen[key] || c.Open.MinorUnits() < 0 {
			return fmt.Errorf("duplicate or negative balance for %q", key)
		}
		seen[key] = true
		if _, err := credit.Compare(c.Open); err != nil {
			return err
		}
	}
	return nil
}

func (policy Policy) ranks() (map[string]int, error) {
	for i, tier := range policy.Tiers {
		if slices.Contains(policy.Tiers[:i], tier) {
			return nil, fmt.Errorf("repeated allocation tier %q", tier)
		}
		switch tier {
		case LiabilityType, TaxType, DueDate, Period:
		default:
			return nil, fmt.Errorf("unknown allocation tier %q", tier)
		}
	}
	ranks := make(map[string]int, len(policy.ComponentOrder))
	for i, code := range policy.ComponentOrder {
		if _, exists := ranks[code]; exists {
			return nil, fmt.Errorf("repeated component %q", code)
		}
		ranks[code] = i
	}
	if policy.LeadComponent != "" {
		if _, ok := ranks[policy.LeadComponent]; !ok {
			return nil, fmt.Errorf("no allocation priority for component %q", policy.LeadComponent)
		}
	}
	return ranks, nil
}

func (policy Policy) compareLead(a, b Component) int {
	if policy.LeadComponent == "" || (a.Code == policy.LeadComponent) == (b.Code == policy.LeadComponent) {
		return 0
	}
	if a.Code == policy.LeadComponent {
		return -1
	}
	return 1
}

func (tier Tier) compare(a, b Component) int {
	switch tier {
	case LiabilityType:
		return cmp.Compare(a.LiabilityType, b.LiabilityType)
	case TaxType:
		return cmp.Compare(a.TaxType, b.TaxType)
	case DueDate:
		return cmp.Compare(a.DueDate, b.DueDate)
	default: // Period
		return cmp.Or(cmp.Compare(a.PeriodStart, b.PeriodStart), cmp.Compare(a.PeriodEnd, b.PeriodEnd))
	}
}
