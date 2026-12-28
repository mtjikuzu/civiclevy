package accounting

import "testing"

func TestRefundInterestCreditLimits(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                          string
		due, posted, floor, cap, year int64
		want                          int64
	}{
		{"no limits credits the remainder", 1712, 0, 0, 0, 0, 1712},
		{"later instruction credits only the difference", 11212, 9500, 0, 0, 0, 1712},
		{"unchanged due credits nothing", 9500, 9500, 0, 0, 0, 0},
		{"reduced due credits nothing", 9500, 10000, 0, 0, 0, 0},
		{"below floor credits nothing", 40, 0, 100, 0, 0, 0},
		{"at floor credits the amount", 100, 0, 100, 0, 0, 100},
		{"floor applies to the difference", 1040, 1000, 100, 0, 0, 0},
		{"floor does not block above it", 101, 0, 100, 0, 0, 101},
		{"cap limits to the remaining allowance", 1712, 0, 0, 10000, 9500, 500},
		{"cap at the allowance credits nothing", 1712, 0, 0, 10000, 10000, 0},
		{"cap below the allowance credits nothing", 1712, 0, 0, 10000, 10500, 0},
		{"cap above the difference credits the difference", 1500, 0, 0, 1712, 0, 1500},
		{"floor then cap stops at the allowance", 1712, 0, 1000, 10000, 9500, 500},
		{"floor blocks before the cap", 40, 0, 100, 10000, 9500, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := refundInterestCredit(tc.due, tc.posted, tc.floor, tc.cap, tc.year); got != tc.want {
				t.Fatalf("credit = %d, want %d", got, tc.want)
			}
		})
	}
}
