package countrypack

import (
	"fmt"
	"slices"
	"strings"
)

// AllocationPolicy orders liabilities by tier, then by chart component code.
type AllocationPolicy struct {
	Tiers          []string    `json:"tiers"`
	ComponentOrder []string    `json:"componentOrder"`
	Earmarking     bool        `json:"earmarking"`
	Sweep          SweepPolicy `json:"sweep"`
}

// SweepPolicy controls which credits a sweep may use.
type SweepPolicy struct {
	CrossTax         bool `json:"crossTax"`
	ExcludeGenerated bool `json:"excludeGenerated"`
}

func (a AllocationPolicy) validate(chart []ChartAccount) error {
	const tiers = "accounting.allocation.tiers"
	allowed := []string{"liability_type", "tax_type", "due_date", "period"}
	if len(a.Tiers) == 0 {
		return invalid(tiers, "at least one tier required")
	}
	for i, tier := range a.Tiers {
		if !slices.Contains(allowed, tier) {
			return invalid(tiers, "unknown tier, allowed names are "+strings.Join(allowed, ", "))
		}
		if slices.Contains(a.Tiers[:i], tier) {
			return invalid(tiers, "repeated tier")
		}
	}

	const order = "accounting.allocation.componentOrder"
	if err := unique(order, a.ComponentOrder, func(code string) string { return code }); err != nil {
		return err
	}
	for _, code := range a.ComponentOrder {
		if !validComponent(code) {
			return invalid(order, "unknown component")
		}
	}
	for _, account := range chart {
		if account.Component != "" && !slices.Contains(a.ComponentOrder, account.Component) {
			return invalid(order, fmt.Sprintf("missing chart component %q", account.Component))
		}
	}
	return nil
}
