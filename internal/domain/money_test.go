package domain

import (
	"math"
	"testing"
)

func TestMoneyChecksSignedBoundsAndUnits(t *testing.T) {
	t.Parallel()
	unit := func(currency string, scale int, minor int64) Money {
		m, err := NewMoney(currency, scale, minor)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	one := unit("ABC", 2, 1)
	maxMoney := unit("ABC", 2, math.MaxInt64)
	minMoney := unit("ABC", 2, math.MinInt64)
	if got, err := maxMoney.Add(minMoney); err != nil || got.MinorUnits() != -1 {
		t.Fatalf("sum = %v, %v", got, err)
	}
	if _, err := maxMoney.Add(one); err == nil {
		t.Error("accepted addition overflow")
	}
	if _, err := minMoney.Sub(one); err == nil {
		t.Error("accepted subtraction underflow")
	}
	for _, other := range []Money{unit("DEF", 2, 1), unit("ABC", 1, 1), {}} {
		if _, err := one.Compare(other); err == nil {
			t.Error("compared incompatible units")
		}
		if _, err := one.Add(other); err == nil {
			t.Error("added incompatible units")
		}
		if _, err := one.Sub(other); err == nil {
			t.Error("subtracted incompatible units")
		}
	}
	if _, err := NewMoney("", 2, 1); err == nil {
		t.Error("accepted empty currency")
	}
	if _, err := NewMoney("ABC", 10, 1); err == nil {
		t.Error("accepted unsupported scale")
	}
	if _, _, err := ParseMoneyInput("99999999999999", 8); err == nil {
		t.Error("accepted scaled overflow")
	}
}

func TestMoneyExactProduct(t *testing.T) {
	t.Parallel()
	m, err := NewMoney("ABC", 2, math.MaxInt64)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		rate string
		want int64
		fail bool
	}{
		{"1.000000000", math.MaxInt64, false},
		{"0.5", 1 << 62, false},
		{"0.000000001", 9223372037, false},
		{"1.000000001", 0, true},
	} {
		rate, err := ParseDecimal(tc.rate, 9)
		if err != nil {
			t.Fatal(err)
		}
		got, err := m.Multiply(rate, HalfUp)
		if (err != nil) != tc.fail || got.MinorUnits() != tc.want {
			t.Errorf("rate %s: %v, %v", tc.rate, got, err)
		}
	}
	if _, err := m.Multiply(Decimal{}, HalfUp); err == nil {
		t.Error("accepted missing rate")
	}
	rate, _ := ParseDecimal("1", 0)
	if _, err := m.Multiply(rate, "unknown"); err == nil {
		t.Error("accepted unknown policy")
	}
}

func TestMoneyHalfEvenRoundsOnlyTiesToEven(t *testing.T) {
	t.Parallel()
	rate, err := ParseDecimal("0.1", 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ minor, want int64 }{
		{25, 2}, {35, 4}, {-25, -2}, {-35, -4},
		{5, 0}, {-5, 0},
		{26, 3}, {34, 3}, {-26, -3}, {-34, -3},
	} {
		m, err := NewMoney("ABC", 2, tc.minor)
		if err != nil {
			t.Fatal(err)
		}
		got, err := m.Multiply(rate, HalfEven)
		if err != nil || got.MinorUnits() != tc.want {
			t.Errorf("%d minor units × %s = %d, %v, want %d", tc.minor, rate, got.MinorUnits(), err, tc.want)
		}
	}
}

func TestMoneyStringFormatsAtScale(t *testing.T) {
	t.Parallel()
	cases := []struct {
		scale int
		minor int64
		want  string
	}{
		{scale: 2, minor: 1500000, want: "15000.00"},
		{scale: 2, minor: -2000000, want: "-20000.00"},
		{scale: 2, minor: -5, want: "-0.05"},
		{scale: 2, minor: 0, want: "0.00"},
		{scale: 0, minor: 42, want: "42"},
		{scale: 3, minor: 7, want: "0.007"},
	}
	for _, tc := range cases {
		money, err := NewMoney("ABC", tc.scale, tc.minor)
		if err != nil {
			t.Fatalf("NewMoney(%d, %d): %v", tc.scale, tc.minor, err)
		}
		if got := money.String(); got != tc.want {
			t.Errorf("Money(%d, %d).String() = %q, want %q", tc.scale, tc.minor, got, tc.want)
		}
	}
}

func TestNewRoundedMoneyRejectsMissingFraction(t *testing.T) {
	t.Parallel()
	if _, err := NewRoundedMoney("ABC", 2, nil, HalfUp); err == nil {
		t.Fatal("accepted missing fraction")
	}
}
