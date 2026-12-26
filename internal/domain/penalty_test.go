package domain

import "testing"

func TestPenaltyRuleRequiresOneValidCapAndNonnegativeRelief(t *testing.T) {
	t.Parallel()
	for _, rule := range []PenaltyRule{
		{Formula: "unexpected", CapRatio: "1"},
		{Formula: Fixed, CapRatio: "1", WaiveFirst: -1},
		{Formula: Fixed},
		{Formula: Fixed, CapAmount: "10", CapRatio: "1"},
		{Formula: Fixed, CapAmount: "10.001"},
		{Formula: Fixed, CapRatio: "-1"},
	} {
		if err := rule.Validate(2); err == nil {
			t.Errorf("accepted %+v", rule)
		}
	}
}
