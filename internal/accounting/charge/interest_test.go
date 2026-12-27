package charge

import (
	"math"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	day1          = "2024-01-01"
	day10         = "2024-01-10"
	day16         = "2024-01-16"
	day31         = "2024-01-31"
	twelvePercent = "0.12"
	february      = "2024-02-01"
	march         = "2024-03-01"
)

func interestMoney(t *testing.T, minor int64) domain.Money {
	t.Helper()
	amount, err := domain.NewMoney("ABC", 2, minor)
	if err != nil {
		t.Fatal(err)
	}
	return amount
}

func annualRate(t *testing.T, raw string) domain.Decimal {
	t.Helper()
	rate, err := domain.ParseDecimal(raw, 9)
	if err != nil {
		t.Fatal(err)
	}
	return rate
}

func TestSimpleInterest(t *testing.T) {
	t.Parallel()
	full := interestMoney(t, 1_000_000)
	unpaid := []PrincipalPeriod{{day1, day31, full, 0}}
	paidDown := []PrincipalPeriod{{day1, day10, full, 0}, {day10, day31, interestMoney(t, 600_000), 0}}
	twelve := annualRate(t, twelvePercent)
	rates := []InterestRate{{day1, "", twelve}}
	changed := []InterestRate{{day1, day16, twelve}, {day16, day31, annualRate(t, "0.18")}}
	for _, tc := range []struct {
		name      string
		principal []PrincipalPeriod
		rates     []InterestRate
		count     DayCount
		want      int64
	}{
		{"30 actual days over 365", unpaid, rates, Act365, 9863},
		{"30 actual days over 360", unpaid, rates, Act360, 10000},
		// 15 days at 12% earn 50.00 and 15 days at 18% earn 75.00.
		{"new rate on day 16", unpaid, changed, Act360, 12500},
		// 9 days on 10,000 earn 30.00 and 21 days on 6,000 earn 42.00.
		{"payment on day 10", paidDown, rates, Act360, 7200},
		{"payment before rate change", paidDown, changed, Act360, 8700},
		{"31st counts as the 30th", unpaid, rates, Thirty360, 9667},
		{"February has 30 convention days", []PrincipalPeriod{
			{february, march, full, 0},
		}, rates, Thirty360, 10000},
		{"leap day earns interest", []PrincipalPeriod{
			{february, march, full, 0},
		}, rates, Act360, 9667},
		{"held slice earns only on the remainder", []PrincipalPeriod{
			{day1, day31, interestMoney(t, 5_000_000), 3_500_000},
		}, rates, Act360, 15_000},
		{"held slice covering all earns nothing", []PrincipalPeriod{
			{day1, day31, full, 1_000_000},
		}, rates, Act360, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := SimpleInterest(tc.principal, tc.rates, tc.count, domain.HalfUp)
			if err != nil || got != interestMoney(t, tc.want) {
				t.Fatalf("interest = %v, %v, want %d minor units", got, err, tc.want)
			}
		})
	}
}

func TestSimpleInterestRoundsOnlyTheTotal(t *testing.T) {
	t.Parallel()
	// Two slices of 0.75 and 1.75 minor units sum to exactly 2.5.
	principal := interestMoney(t, 250)
	timeline := []PrincipalPeriod{{day1, day10, principal, 0}, {day10, day31, principal, 0}}
	rates := []InterestRate{{day1, "", annualRate(t, twelvePercent)}}
	for policy, want := range map[string]int64{domain.HalfEven: 2, domain.HalfUp: 3} {
		got, err := SimpleInterest(timeline, rates, Act360, policy)
		if err != nil || got.MinorUnits() != want {
			t.Errorf("%s = %v, %v, want %d minor units", policy, got, err, want)
		}
	}
}

func TestSimpleInterestInvariantAtEverySplit(t *testing.T) {
	t.Parallel()
	const from, until = "2023-12-28", "2024-03-03"
	start, _ := time.Parse(time.DateOnly, from)
	end, _ := time.Parse(time.DateOnly, until)
	amount := interestMoney(t, math.MaxInt64)
	rate := annualRate(t, "0.123456789")
	whole := []PrincipalPeriod{{from, until, amount, 0}}
	rates := []InterestRate{{from, day16, rate}, {day16, "", annualRate(t, "0.08")}}
	for _, count := range []DayCount{Act365, Act360, Thirty360} {
		want, err := SimpleInterest(whole, rates, count, domain.HalfEven)
		if err != nil {
			t.Fatal(err)
		}
		for day := start.AddDate(0, 0, 1); day.Before(end); day = day.AddDate(0, 0, 1) {
			split := day.Format(time.DateOnly)
			parts := []PrincipalPeriod{{from, split, amount, 0}, {split, until, amount, 0}}
			got, err := SimpleInterest(parts, rates, count, domain.HalfEven)
			if err != nil || got != want {
				t.Fatalf("%s split at %s = %v, %v, want %v", count, split, got, err, want)
			}
		}
	}
}

func TestSimpleInterestRejectsInvalidInputs(t *testing.T) {
	t.Parallel()
	amount := interestMoney(t, 10_000)
	other, err := domain.NewMoney("DEF", 2, 10_000)
	if err != nil {
		t.Fatal(err)
	}
	timeline := []PrincipalPeriod{{day1, day31, amount, 0}}
	rate := annualRate(t, twelvePercent)
	rates := []InterestRate{{day1, "", rate}}
	for _, tc := range []struct {
		name      string
		principal []PrincipalPeriod
		rates     []InterestRate
		count     DayCount
	}{
		{"missing timeline", nil, rates, Act365},
		{"negative unpaid", []PrincipalPeriod{{day1, day31, interestMoney(t, -1), 0}}, rates, Act365},
		{"negative held slice", []PrincipalPeriod{{day1, day31, amount, -1}}, rates, Act365},
		{"held slice above unpaid", []PrincipalPeriod{{day1, day31, amount, 10_001}}, rates, Act365},
		{"mixed units", []PrincipalPeriod{{day1, day10, amount, 0}, {day10, day31, other, 0}}, rates, Act365},
		{"timeline gap", []PrincipalPeriod{{day1, day10, amount, 0}, {day16, day31, amount, 0}}, rates, Act365},
		{"bad start", []PrincipalPeriod{{"2024-01-09x", day31, amount, 0}}, rates, Act365},
		{"bad end", []PrincipalPeriod{{day1, "2024-02-30", amount, 0}}, rates, Act365},
		{"unknown day count", timeline, rates, "unknown"},
		{"missing initial rate", timeline, []InterestRate{{day10, "", rate}}, Act365},
		{"expired rate", timeline, []InterestRate{{day1, day16, rate}}, Act365},
		{"rate gap", timeline, []InterestRate{{day1, day10, rate}, {day16, "", rate}}, Act365},
		{"rate overlap", timeline, []InterestRate{{day1, day16, rate}, {day10, "", rate}}, Act365},
		{"invalid rate start", timeline, []InterestRate{{"", "", rate}}, Act365},
		{"reversed rate", timeline, []InterestRate{{day16, day1, rate}}, Act365},
		{"unset rate", timeline, []InterestRate{{From: day1}}, Act365},
		{"overflow", []PrincipalPeriod{{day1, "2035-01-01", interestMoney(t, math.MaxInt64), 0}}, rates, Act365},
	} {
		if got, err := SimpleInterest(tc.principal, tc.rates, tc.count, domain.HalfUp); err == nil {
			t.Errorf("%s: unexpected interest %v", tc.name, got)
		}
	}
}
