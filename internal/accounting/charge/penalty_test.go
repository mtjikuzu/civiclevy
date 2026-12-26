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
