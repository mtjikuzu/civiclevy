package filing

import (
	"reflect"
	"testing"
)

func TestTrailingNilPeriodsStopsAtFirstNonNilAndReturnsChronological(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		rows []chronicNilStandingPeriod
		want []ChronicNilDetectedPeriod
	}{
		{"empty", nil, []ChronicNilDetectedPeriod{}},
		{
			"stops at latest non-nil",
			[]chronicNilStandingPeriod{
				{periodStart: "2027-03-01", periodEnd: "2027-04-01", nil: false},
				{periodStart: "2027-02-01", periodEnd: "2027-03-01", nil: true},
			},
			[]ChronicNilDetectedPeriod{},
		},
		{
			"reverses the trailing run",
			[]chronicNilStandingPeriod{
				{periodStart: "2027-03-01", periodEnd: "2027-04-01", nil: true},
				{periodStart: "2027-02-01", periodEnd: "2027-03-01", nil: true},
				{periodStart: "2027-01-01", periodEnd: "2027-02-01", nil: false},
				{periodStart: "2026-12-01", periodEnd: "2027-01-01", nil: true},
			},
			[]ChronicNilDetectedPeriod{
				{PeriodStart: "2027-02-01", PeriodEnd: "2027-03-01"},
				{PeriodStart: "2027-03-01", PeriodEnd: "2027-04-01"},
			},
		},
		{
			"breaks at an unfiled gap",
			[]chronicNilStandingPeriod{
				{periodStart: "2027-03-01", periodEnd: "2027-04-01", nil: true},
				{periodStart: "2027-02-01", periodEnd: "2027-03-01", nil: false},
				{periodStart: "2027-01-01", periodEnd: "2027-02-01", nil: true},
			},
			[]ChronicNilDetectedPeriod{
				{PeriodStart: "2027-03-01", PeriodEnd: "2027-04-01"},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := trailingNilPeriods(tc.rows)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("trailingNilPeriods = %+v, want %+v", got, tc.want)
			}
		})
	}
}
