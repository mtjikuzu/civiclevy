package charge

import (
	"errors"
	"math"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	penaltyJanuaryStart = "2026-01-01"
	penaltyMarchEnd     = "2026-03-31"
)

func examplePenalty(formula, rate string) Penalty {
	return Penalty{
		Rule:     domain.PenaltyRule{Formula: formula, CapRatio: "1"},
		Currency: "ABC", Scale: 2, Rounding: domain.HalfUp,
		RateOn: func(string) (domain.Decimal, error) { return domain.ParseDecimal(rate, 9) },
	}
}

func TestMonthlyPenaltyCapsAtTax(t *testing.T) {
	t.Parallel()
	p := examplePenalty(domain.PercentPerMonthUnpaid, "0.10")
	for _, tc := range []struct {
		through, want string
		capped        bool
	}{
		{penaltyMarchEnd, "3000.00", false},
		{"2026-10-01", "10000.00", true},
		{"2026-12-31", "10000.00", true},
	} {
		got, err := p.Calculate(Facts{TaxMinor: 1_000_000, From: penaltyJanuaryStart, Through: tc.through})
		if err != nil || got.Amount.String() != tc.want || got.Capped != tc.capped {
			t.Errorf("through %s: got %+v, %v, want %s, capped=%t", tc.through, got, err, tc.want, tc.capped)
		}
	}
}

func TestPenaltyRoundsOnlyAfterSummingAndCapping(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, formula, rate, amount, ratio string
		tax, want                          int64
		capped                             bool
	}{
		{"fixed share cap", domain.Fixed, "10", "", "0.5", 5, 2, true},
		{"tax amount cap", domain.PercentOfTax, "0.05", "50", "", 200_000, 5000, true},
		{"monthly fractions", domain.PercentPerMonthUnpaid, "0.1", "", "1", 5, 2, false},
		{"daily fractions", domain.PerDayLate, "0.005", "1", "", 0, 45, false},
		{"large intermediate", domain.PercentPerMonthUnpaid, "2", "", "1", math.MaxInt64, math.MaxInt64, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := examplePenalty(tc.formula, tc.rate)
			p.Rule.CapAmount, p.Rule.CapRatio = tc.amount, tc.ratio
			p.Rounding = domain.HalfEven
			got, err := p.Calculate(Facts{TaxMinor: tc.tax, From: penaltyJanuaryStart, Through: penaltyMarchEnd})
			if err != nil || got.Amount.MinorUnits() != tc.want || got.Capped != tc.capped {
				t.Fatalf("got %+v, %v, want %d, capped=%t", got, err, tc.want, tc.capped)
			}
		})
	}
}

func TestFirstLateFilingsAreRelievedUpToLookbackCount(t *testing.T) {
	t.Parallel()
	p := examplePenalty(domain.PercentOfTax, "0.05")
	p.Rule.WaiveFirst = 2
	for prior, want := range []int64{0, 0, 10_000} {
		got, err := p.Calculate(Facts{TaxMinor: 200_000, From: penaltyJanuaryStart, Through: penaltyJanuaryStart, PriorLateFilings: prior})
		if err != nil || got.Amount.MinorUnits() != want || got.Relieved != (prior < 2) || got.Capped {
			t.Errorf("prior=%d: got %+v, %v", prior, got, err)
		}
	}
}

func TestPenaltyRejectsInvalidInputsAndMissingRates(t *testing.T) {
	t.Parallel()
	p := examplePenalty(domain.PerDayLate, "1")
	for _, f := range []Facts{
		{From: "invalid", Through: penaltyMarchEnd}, {From: penaltyJanuaryStart, Through: "invalid"},
		{From: penaltyMarchEnd, Through: penaltyJanuaryStart}, {From: penaltyJanuaryStart, Through: penaltyMarchEnd, TaxMinor: -1},
		{From: penaltyJanuaryStart, Through: penaltyMarchEnd, PriorLateFilings: -1},
	} {
		if _, err := p.Calculate(f); err == nil {
			t.Errorf("accepted %+v", f)
		}
	}
	missing := errors.New("missing rate")
	p.RateOn = func(day string) (domain.Decimal, error) {
		if day == penaltyJanuaryStart {
			return domain.ParseDecimal("1", 0)
		}
		return domain.Decimal{}, missing
	}
	if _, err := p.Calculate(Facts{TaxMinor: 100, From: penaltyJanuaryStart, Through: penaltyMarchEnd}); !errors.Is(err, missing) {
		t.Fatalf("missing rate after first day: %v", err)
	}
}

func TestFixedAndDailyUseDifferentRateDates(t *testing.T) {
	t.Parallel()
	for formula, want := range map[string]string{domain.Fixed: "1.25", domain.PerDayLate: "3.75"} {
		p := examplePenalty(formula, "1.25")
		p.Rule.CapRatio, p.Rule.CapAmount = "", "10"
		p.RateOn = func(day string) (domain.Decimal, error) {
			if day == penaltyJanuaryStart {
				return domain.ParseDecimal("1.25", 2)
			}
			return domain.ParseDecimal("2.50", 2)
		}
		got, err := p.Calculate(Facts{From: penaltyJanuaryStart, Through: "2026-01-02"})
		if err != nil || got.Amount.String() != want {
			t.Errorf("%s: got %+v, %v, want %s", formula, got, err, want)
		}
	}
}

func TestPenaltyRejectsInvalidPolicyAndOverflow(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*Penalty){
		"formula":  func(p *Penalty) { p.Rule.Formula = "other" },
		"unit":     func(p *Penalty) { p.Scale = -1 },
		"rate":     func(p *Penalty) { p.RateOn = func(string) (domain.Decimal, error) { return domain.Decimal{}, nil } },
		"overflow": func(p *Penalty) { p.Rule.CapRatio = "2" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := examplePenalty(domain.PercentOfTax, "2")
			change(&p)
			if _, err := p.Calculate(Facts{From: penaltyJanuaryStart, Through: penaltyJanuaryStart, TaxMinor: math.MaxInt64}); err == nil {
				t.Fatal("expected calculation error")
			}
		})
	}
}

func penaltyMoney(t *testing.T, minor int64) domain.Money {
	t.Helper()
	m, err := domain.NewMoney("ABC", 2, minor)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestMonthlyPenaltyOverPrincipalTimeline(t *testing.T) {
	t.Parallel()
	full, half := penaltyMoney(t, 1_000_000), penaltyMoney(t, 600_000)
	p := examplePenalty(domain.PercentPerMonthUnpaid, "0.10")
	for _, tc := range []struct {
		name    string
		periods []PenaltyPeriod
		through string
		want    string
		capped  bool
	}{
		{"one day past due", []PenaltyPeriod{{From: "2026-01-01", Unpaid: full}}, "2026-01-02", "1000.00", false},
		{"partial first month and later month start", []PenaltyPeriod{
			{From: "2026-01-20", Until: "2026-02-01", Unpaid: full}, {From: "2026-02-01", Unpaid: half},
		}, "2026-02-10", "1600.00", false},
		{"paid before the second month", []PenaltyPeriod{
			{From: "2026-01-01", Until: "2026-02-01", Unpaid: full}, {From: "2026-02-01", Unpaid: penaltyMoney(t, 0)},
		}, "2026-02-15", "1000.00", false},
		{"cap reached", []PenaltyPeriod{{From: "2026-01-01", Unpaid: full}}, "2026-10-01", "10000.00", true},
		{"capped month adds nothing", []PenaltyPeriod{{From: "2026-01-01", Unpaid: full}}, "2026-11-01", "10000.00", true},
		{"stopped month is skipped", []PenaltyPeriod{
			{From: "2026-01-01", Until: "2026-02-01", Unpaid: full, Stopped: true}, {From: "2026-02-01", Unpaid: full},
		}, "2026-02-15", "1000.00", false},
		{"held slice is excluded", []PenaltyPeriod{
			{From: "2026-01-01", Unpaid: penaltyMoney(t, 5_000_000), HeldMinor: 3_500_000},
		}, "2026-01-02", "1500.00", false},
		{"held slice covering all is skipped", []PenaltyPeriod{
			{From: "2026-01-01", Unpaid: full, HeldMinor: 1_000_000},
		}, "2026-02-15", "0.00", false},
		{"before the due date", []PenaltyPeriod{{From: "2026-02-01", Unpaid: full}}, "2026-01-31", "0.00", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := p.MonthlyPenalty(tc.periods, tc.through)
			if err != nil || got.Amount.String() != tc.want || got.Capped != tc.capped {
				t.Fatalf("got %+v, %v, want %s capped=%t", got, err, tc.want, tc.capped)
			}
		})
	}
}

func TestMonthlyPenaltyUsesMonthFirstRateAndRoundsOnce(t *testing.T) {
	t.Parallel()
	p := examplePenalty(domain.PercentPerMonthUnpaid, "0.10")
	p.RateOn = func(day string) (domain.Decimal, error) {
		if day < "2026-02-15" {
			return domain.ParseDecimal("0.10", 9)
		}
		return domain.ParseDecimal("0.20", 9)
	}
	got, err := p.MonthlyPenalty([]PenaltyPeriod{{From: "2026-01-31", Unpaid: penaltyMoney(t, 1_000_000)}}, "2026-03-05")
	if err != nil || got.Amount.String() != "4000.00" {
		t.Fatalf("rate slices = %+v, %v, want 4000.00", got, err)
	}
	p = examplePenalty(domain.PercentPerMonthUnpaid, "0.10")
	p.Rounding = domain.HalfEven
	got, err = p.MonthlyPenalty([]PenaltyPeriod{{From: "2026-01-01", Unpaid: penaltyMoney(t, 5)}}, "2026-03-31")
	if err != nil || got.Amount.MinorUnits() != 2 || got.Capped {
		t.Fatalf("single rounding = %+v, %v, want 2 minor units", got, err)
	}
}

func TestMonthlyPenaltyRejectsInvalidInputs(t *testing.T) {
	t.Parallel()
	full := penaltyMoney(t, 100)
	base := examplePenalty(domain.PercentPerMonthUnpaid, "0.10")
	closed := func(p Penalty) Penalty { p.Rule.Formula = domain.PercentOfTax; return p }
	other := func() domain.Money {
		m, err := domain.NewMoney("XYZ", 2, 100)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}()
	missing := errors.New("missing rate")
	for _, tc := range []struct {
		name    string
		penalty Penalty
		periods []PenaltyPeriod
		through string
	}{
		{"formula", closed(base), []PenaltyPeriod{{From: "2026-01-01", Unpaid: full}}, "2026-01-02"},
		{"nil rate", func() Penalty { p := base; p.RateOn = nil; return p }(), []PenaltyPeriod{{From: "2026-01-01", Unpaid: full}}, "2026-01-02"},
		{"empty periods", base, nil, "2026-01-02"},
		{"bad start", base, []PenaltyPeriod{{From: "not-a-day", Unpaid: full}}, "2026-01-02"},
		{"bad through", base, []PenaltyPeriod{{From: "2026-01-01", Unpaid: full}}, "not-a-day"},
		{"gap", base, []PenaltyPeriod{{From: "2026-01-01", Until: "2026-02-01", Unpaid: full}, {From: "2026-02-02", Unpaid: full}}, "2026-02-05"},
		{"non-last open", base, []PenaltyPeriod{{From: "2026-01-01", Unpaid: full}, {From: "2026-02-01", Unpaid: full}}, "2026-02-05"},
		{"bad until", base, []PenaltyPeriod{{From: "2026-01-01", Until: "2026-01-01", Unpaid: full}}, "2026-01-02"},
		{"negative unpaid", base, []PenaltyPeriod{{From: "2026-01-01", Unpaid: penaltyMoney(t, -1)}}, "2026-01-02"},
		{"negative held slice", base, []PenaltyPeriod{{From: "2026-01-01", Unpaid: full, HeldMinor: -1}}, "2026-01-02"},
		{"held slice above unpaid", base, []PenaltyPeriod{{From: "2026-01-01", Unpaid: full, HeldMinor: 101}}, "2026-01-02"},
		{"mixed currency", base, []PenaltyPeriod{{From: "2026-01-01", Unpaid: other}}, "2026-01-02"},
		{"bad currency", func() Penalty { p := base; p.Currency = ""; return p }(), []PenaltyPeriod{{From: "2026-01-01", Unpaid: full}}, "2026-01-02"},
		{"bad cap", func() Penalty { p := base; p.Rule.CapRatio = ""; return p }(), []PenaltyPeriod{{From: "2026-01-01", Unpaid: full}}, "2026-01-02"},
		{"closed tail", base, []PenaltyPeriod{{From: "2026-01-01", Until: "2026-02-01", Unpaid: full}}, "2026-02-02"},
		{"missing later rate", func() Penalty {
			p := base
			p.RateOn = func(day string) (domain.Decimal, error) {
				if day == "2026-01-01" {
					return domain.ParseDecimal("0.10", 9)
				}
				return domain.Decimal{}, missing
			}
			return p
		}(), []PenaltyPeriod{{From: "2026-01-01", Unpaid: full}}, "2026-02-02"},
		{"bad rate", func() Penalty {
			p := base
			p.RateOn = func(string) (domain.Decimal, error) { return domain.Decimal{}, nil }
			return p
		}(), []PenaltyPeriod{{From: "2026-01-01", Unpaid: full}}, "2026-01-02"},
		{"overflow", func() Penalty {
			p := examplePenalty(domain.PercentPerMonthUnpaid, "2")
			p.Rule.CapRatio = "2"
			return p
		}(), []PenaltyPeriod{{From: "2026-01-01", Unpaid: penaltyMoney(t, math.MaxInt64)}}, "2026-01-02"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := tc.penalty.MonthlyPenalty(tc.periods, tc.through); err == nil {
				t.Fatalf("accepted %+v", tc)
			}
		})
	}
}

func TestPenaltyCapRoundsWithoutEvaluatingRate(t *testing.T) {
	t.Parallel()
	p := examplePenalty(domain.PercentOfTax, "")
	p.Rule.CapRatio = "0.25"
	if _, err := p.Cap(-1); err == nil {
		t.Fatal("negative basis accepted")
	}
	got, err := p.Cap(102)
	if err != nil || got.MinorUnits() != 26 {
		t.Fatalf("cap %v, %v", got, err)
	}
	noCurrency := p
	noCurrency.Currency = ""
	if _, err := noCurrency.Cap(102); err == nil {
		t.Fatal("missing currency accepted")
	}
	p.Rule.CapAmount = "1"
	if _, err := p.Cap(102); err == nil {
		t.Fatal("ambiguous cap accepted")
	}
}
