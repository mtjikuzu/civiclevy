package countrypack

import (
	"slices"
	"strings"
	"testing"
)

func TestReferenceArrearsEscalationAges(t *testing.T) {
	t.Parallel()
	p, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(p.Accounting.Arrears.EscalationAges, []int{30, 60, 90}) {
		t.Fatalf("escalation ages = %v", p.Accounting.Arrears.EscalationAges)
	}
}

func TestArrearsPolicyRejectsInvalidAges(t *testing.T) {
	t.Parallel()
	p, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		ages []int
	}{
		{"missing ages", nil},
		{"zero age", []int{0, 30}},
		{"negative age", []int{-1, 30}},
		{"duplicate age", []int{30, 30}},
		{"unsorted ages", []int{60, 30}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			q := *p
			q.Accounting.Arrears.EscalationAges = tc.ages
			if err := q.checkAccounting(); err == nil ||
				!strings.Contains(err.Error(), "accounting.arrears.escalationAges") {
				t.Fatalf("expected escalation age refusal, got %v", err)
			}
		})
	}
}
