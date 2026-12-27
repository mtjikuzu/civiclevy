package charge

import (
	"math"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestInterestCapCountsAlreadyDue(t *testing.T) {
	t.Parallel()
	full := interestMoney(t, 1_000_000)
	ratio := annualRate(t, "1")
	policy := InterestPolicy{DayCount: Act360, Rounding: domain.HalfUp, Compounding: Simple, CapRatio: &ratio}
	// 24 days at 12% on 10,000 earn 80. Only 50 fit under the cap.
	principal := []PrincipalPeriod{{day1, "2024-01-25", full, 0}}
	rates := []InterestRate{{day1, "", annualRate(t, twelvePercent)}}
	got, err := Interest(principal, rates, policy, interestMoney(t, 995_000))
	if err != nil || got != full {
		t.Fatalf("capped total = %v, %v, want %v", got, err, full)
	}
}

func TestMonthlyInterest(t *testing.T) {
	t.Parallel()
	full := interestMoney(t, 1_000_000)
	half := interestMoney(t, 500_000)
	twelve := annualRate(t, twelvePercent)
	rates := []InterestRate{{day1, "", twelve}}
	policy := InterestPolicy{DayCount: Thirty360, Rounding: domain.HalfUp, Compounding: Monthly}
	for _, tc := range []struct {
		name      string
		principal []PrincipalPeriod
		rates     []InterestRate
		want      int64
	}{
		{"two whole months at one percent", []PrincipalPeriod{{day1, march, full, 0}}, rates, 20_100},
		// February is fully held, including the interest capitalized in January.
		{"hold between charged months", []PrincipalPeriod{
			{day1, february, full, 0}, {february, march, full, 1_000_000}, {march, "2024-04-01", full, 0},
		}, rates, 20_100},
		// January earns 50 + 25. February earns 1% on 5,075.
		{"payment inside January", []PrincipalPeriod{{day1, day16, full, 0}, {day16, march, half, 0}}, rates, 12_575},
		{"payment at month end", []PrincipalPeriod{{day1, february, full, 0}, {february, march, half, 0}}, rates, 15_100},
		// January earns 50 + 100. February earns 2% on 10,150.
		{"rate change inside January", []PrincipalPeriod{{day1, march, full, 0}}, []InterestRate{
			{day1, day16, twelve}, {day16, "", annualRate(t, "0.24")},
		}, 35_300},
		{"partial first month", []PrincipalPeriod{{day16, march, full, 0}}, rates, 15_050},
		// 0.49 + 0.4949 minor units round to one only at the end.
		{"no intermediate rounding", []PrincipalPeriod{{day1, march, interestMoney(t, 49), 0}}, rates, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := Interest(tc.principal, tc.rates, policy, interestMoney(t, 0))
			if err != nil || got != interestMoney(t, tc.want) {
				t.Fatalf("monthly interest = %v, %v, want %d minor units", got, err, tc.want)
			}
		})
	}
}

func TestInterestGrace(t *testing.T) {
	t.Parallel()
	// At 36% on act/360, 10,000 earns 10 per day.
	full := interestMoney(t, 1_000_000)
	zero := interestMoney(t, 0)
	rates := []InterestRate{{day1, "", annualRate(t, "0.36")}}
	const fourDays, fiveDays, tenDays = "2024-01-05", "2024-01-06", "2024-01-11"
	for _, tc := range []struct {
		name      string
		principal []PrincipalPeriod
		from      GraceStart
		want      int64
	}{
		{"paid on fourth day", []PrincipalPeriod{{day1, fourDays, full, 0}}, DueDate, 0},
		{"settled before cutoff", []PrincipalPeriod{{day1, fourDays, full, 0}, {fourDays, tenDays, zero, 0}}, DueDate, 0},
		{"paid on final grace day", []PrincipalPeriod{{day1, fiveDays, full, 0}}, DueDate, 0},
		{"ten days from due date", []PrincipalPeriod{{day1, tenDays, full, 0}}, DueDate, 10_000},
		{"five days after grace", []PrincipalPeriod{{day1, tenDays, full, 0}}, EndOfGrace, 5_000},
		{"partial payment during grace", []PrincipalPeriod{{day1, fourDays, full, 0}, {fourDays, tenDays, interestMoney(t, 400_000), 0}}, EndOfGrace, 2_000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			policy := InterestPolicy{DayCount: Act360, Rounding: domain.HalfUp, Compounding: Simple,
				GraceDays: 5, GraceRunsFrom: tc.from}
			got, err := Interest(tc.principal, rates, policy, zero)
			if err != nil || got != interestMoney(t, tc.want) {
				t.Fatalf("interest after grace = %v, %v, want %d minor units", got, err, tc.want)
			}
		})
	}
}

func TestMonthlyEqualsSimpleWithinOneMonth(t *testing.T) {
	t.Parallel()
	start, _ := time.Parse(time.DateOnly, day1)
	rates := []InterestRate{{day1, day16, annualRate(t, twelvePercent)}, {day16, "", annualRate(t, "0.08")}}
	for _, count := range []DayCount{Act365, Act360, Thirty360} {
		policy := InterestPolicy{DayCount: count, Rounding: domain.HalfEven, Compounding: Monthly}
		for days := 1; days <= 31; days++ {
			until := start.AddDate(0, 0, days).Format(time.DateOnly)
			principal := []PrincipalPeriod{{day1, until, interestMoney(t, math.MaxInt64), 0}}
			want, err := SimpleInterest(principal, rates, count, policy.Rounding)
			if err != nil {
				t.Fatal(err)
			}
			got, err := Interest(principal, rates, policy, interestMoney(t, 0))
			if err != nil || got != want {
				t.Fatalf("%s until %s = %v, %v, want %v", count, until, got, err, want)
			}
		}
	}
}

func TestInterestNeverExceedsCap(t *testing.T) {
	t.Parallel()
	rates := []InterestRate{{day1, "", annualRate(t, twelvePercent)}}
	for _, mode := range []Compounding{Simple, Monthly} {
		for _, percent := range []int64{0, 1, 25, 50, 100, 125} {
			ratio := annualRate(t, interestMoney(t, percent).String())
			policy := InterestPolicy{DayCount: Thirty360, Rounding: domain.HalfUp, Compounding: mode, CapRatio: &ratio}
			for _, unpaid := range []int64{0, 1, 99, 10_000, 999_999} {
				checkCap(t, rates, policy, unpaid, unpaid*percent/100)
			}
		}
	}
}

func checkCap(t *testing.T, rates []InterestRate, policy InterestPolicy, unpaid, limit int64) {
	t.Helper()
	principal := []PrincipalPeriod{{day1, march, interestMoney(t, unpaid), 0}}
	for _, due := range []int64{0, max(0, limit-1), limit, limit + 1} {
		got, err := Interest(principal, rates, policy, interestMoney(t, due))
		if err != nil || got.MinorUnits() > limit || got.MinorUnits() < min(limit, due) {
			t.Fatalf("%s unpaid %d prior %d cap %d: got %v, %v", policy.Compounding, unpaid, due, limit, got, err)
		}
	}
}

func TestInterestCapUsesRemainingTaxBeforeRounding(t *testing.T) {
	t.Parallel()
	// The last unpaid balance is 99 minor units. A 50% cap permits at most
	// 49, even if the raw charge exceeds the representable money range.
	principal := []PrincipalPeriod{
		{day1, february, interestMoney(t, math.MaxInt64), 0},
		{february, march, interestMoney(t, 99), 0},
	}
	rates := []InterestRate{{day1, "", annualRate(t, "24")}}
	ratio := annualRate(t, "0.5")
	policy := InterestPolicy{DayCount: Thirty360, Rounding: domain.HalfUp, Compounding: Monthly, CapRatio: &ratio}
	got, err := Interest(principal, rates, policy, interestMoney(t, 0))
	if err != nil || got != interestMoney(t, 49) {
		t.Fatalf("capped interest = %v, %v, want 0.49", got, err)
	}
}

func TestInterestRejectsInvalidPolicy(t *testing.T) {
	t.Parallel()
	principal := []PrincipalPeriod{{day1, february, interestMoney(t, 1_000_000), 0}}
	rates := []InterestRate{{day1, "", annualRate(t, twelvePercent)}}
	for _, tc := range []struct {
		name  string
		mode  Compounding
		days  int
		from  GraceStart
		ratio *domain.Decimal
	}{
		{"unknown compounding", "daily", 0, "", nil},
		{"negative grace", Simple, -1, DueDate, nil},
		{"unspecified grace start", Simple, 5, "", nil},
		{"unknown grace start", Simple, 5, "payment", nil},
		{"missing ratio value", Monthly, 0, "", &domain.Decimal{}},
	} {
		policy := InterestPolicy{DayCount: Act365, Rounding: domain.HalfUp, Compounding: tc.mode,
			GraceDays: tc.days, GraceRunsFrom: tc.from, CapRatio: tc.ratio}
		if got, err := Interest(principal, rates, policy, interestMoney(t, 0)); err == nil {
			t.Errorf("%s: unexpected interest %v", tc.name, got)
		}
	}
}

func TestInterestRejectsInvalidBalances(t *testing.T) {
	t.Parallel()
	policy := InterestPolicy{DayCount: Act360, Rounding: domain.HalfUp, Compounding: Simple}
	principal := []PrincipalPeriod{{day1, day10, interestMoney(t, 100), 0}}
	rates := []InterestRate{{day1, "", annualRate(t, twelvePercent)}}
	other, err := domain.NewMoney("DEF", 2, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, due := range []domain.Money{interestMoney(t, -1), other} {
		if got, err := Interest(principal, rates, policy, due); err == nil {
			t.Errorf("accepted prior balance %v: interest %v", due, got)
		}
	}
	principal[0].Unpaid = domain.Money{}
	if got, err := SimpleInterest(principal, rates, Act360, domain.HalfUp); err == nil {
		t.Errorf("accepted unitless principal: interest %v", got)
	}
}
