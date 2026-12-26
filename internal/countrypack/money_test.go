package countrypack

import (
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// TestParseMoneyMinor proves exact decimal parsing and precision rejection.
func TestParseMoneyMinor(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	tests := []struct {
		name    string
		in      string
		want    int64
		wantErr bool
	}{
		{name: "whole", in: "100000", want: 10000000},
		{name: "two decimals", in: "100000.00", want: 10000000},
		{name: "one decimal", in: "5.5", want: 550},
		{name: "zero", in: "0.00", want: 0},
		{name: "excess precision", in: "1.001", wantErr: true},
		{name: "empty", in: "", wantErr: true},
		{name: "negative", in: "-1", wantErr: true},
		{name: "letters", in: "abc", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_ = t.Context()
			got, err := parseMoneyMinor(tt.in, 2)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("parseMoneyMinor(%q) = %d, want error", tt.in, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseMoneyMinor(%q) error = %v", tt.in, err)
			}
			if got != tt.want {
				t.Fatalf("parseMoneyMinor(%q) = %d, want %d", tt.in, got, tt.want)
			}
		})
	}
}

func TestVATRejectsInvalidMoneyBeforeChoosingBand(t *testing.T) {
	t.Parallel()
	p, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	for _, turnover := range []string{"-1", "1.001", "184467440737095516.16"} {
		if voluntary, band := p.vatBand(turnover, p.ValidFrom); voluntary || band != vatBandInvalid {
			t.Errorf("turnover %q selected band %d", turnover, band)
		}
	}
	p.Taxes.VAT.DirectFrom = "bad"
	if _, band := p.vatBand("10", p.ValidFrom); band != vatBandInvalid {
		t.Errorf("invalid threshold selected band %d", band)
	}
}

func TestPackMoneySubtractsExactlyAndRoundsCalculatedTiesAwayFromZero(t *testing.T) {
	t.Parallel()
	p, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	amount := func(s string) domain.Money {
		m, err := p.Money(s)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	difference, err := amount("0.30").Sub(amount("0.10"))
	if err != nil {
		t.Fatal(err)
	}
	if order, err := difference.Compare(amount("0.20")); err != nil || order != 0 {
		t.Fatalf("difference comparison = %d, %v", order, err)
	}
	negative, err := amount("0").Sub(amount("1"))
	if err != nil {
		t.Fatal(err)
	}
	rate, err := domain.ParseDecimal("1.005", 3)
	if err != nil {
		t.Fatal(err)
	}
	for sign, input := range map[int64]domain.Money{1: amount("1"), -1: negative} {
		result, err := input.Multiply(rate, p.Rounding)
		if err != nil || result.MinorUnits() != sign*101 {
			t.Errorf("rounded result = %v, %v", result, err)
		}
	}
}

func TestPackAcceptsHalfEvenRounding(t *testing.T) {
	t.Parallel()
	p, err := loadMutated(t, func(m map[string]any) {
		set(m, "rounding", "half_even")
	})
	if err != nil {
		t.Fatal(err)
	}
	if p.Rounding != domain.HalfEven {
		t.Errorf("rounding = %q, want half_even", p.Rounding)
	}
}

func TestPackRejectsBankerAndNamesAllowedRoundingModes(t *testing.T) {
	t.Parallel()
	_, err := loadMutated(t, func(m map[string]any) {
		set(m, "rounding", "banker")
	})
	if err == nil || !strings.Contains(err.Error(), "half_up") || !strings.Contains(err.Error(), "half_even") {
		t.Errorf("expected an error naming half_up and half_even, got %v", err)
	}
}

func TestPackRejectsOutOfRangeThresholds(t *testing.T) {
	t.Parallel()
	p, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	p.FractionalDigits = 8
	const tooLarge = "99999999999999"
	p.Taxes.VAT.VoluntaryFrom = tooLarge
	if err := p.checkThresholds(); err == nil {
		t.Error("accepted overflowing VAT threshold")
	}
	p.Deregistration.BalanceTolerance = tooLarge
	if err := p.checkDeregistrationRange(); err == nil {
		t.Error("accepted overflowing tolerance")
	}
}
