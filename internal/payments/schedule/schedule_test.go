package schedule

import (
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const testCurrency = "XXX"

func money(t *testing.T, minor int64) domain.Money {
	t.Helper()
	m, err := domain.NewMoney(testCurrency, 2, minor)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func decimal(t *testing.T, raw string) domain.Decimal {
	t.Helper()
	d, err := domain.ParseDecimal(raw, 9)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

type computeFunc func(domain.Money, domain.Decimal, int, string) ([]Instalment, error)

var methods = []computeFunc{Annuity, EqualPrincipal}

func sumCapitals(t *testing.T, plan []Instalment) int64 {
	t.Helper()
	var total int64
	for i, inst := range plan {
		if inst.Capital.MinorUnits() < 0 || inst.Interest.MinorUnits() < 0 {
			t.Fatalf("instalment %d is negative: %+v", i+1, inst)
		}
		total += inst.Capital.MinorUnits()
	}
	return total
}

func total(inst Instalment) int64 {
	return inst.Capital.MinorUnits() + inst.Interest.MinorUnits()
}

func TestAnnuityWorkedExample(t *testing.T) {
	t.Parallel()
	got, err := Annuity(money(t, 1_200_000), decimal(t, "0.01"), 12, domain.HalfUp)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 12 {
		t.Fatalf("len = %d, want 12", len(got))
	}
	for i := range 11 {
		if total(got[i]) != 106_619 {
			t.Fatalf("instalment %d total = %d, want 1066.19", i+1, total(got[i]))
		}
	}
	if sum := sumCapitals(t, got); sum != 1_200_000 {
		t.Fatalf("capital sum = %d, want 1200000", sum)
	}
	if got[0].Capital != money(t, 94_619) || got[0].Interest != money(t, 12_000) {
		t.Fatalf("first instalment = %+v", got[0])
	}
	if got[11].Capital != money(t, 105_559) || got[11].Interest != money(t, 1_056) {
		t.Fatalf("last instalment = %+v", got[11])
	}
}

func TestEqualPrincipalWorkedExample(t *testing.T) {
	t.Parallel()
	got, err := EqualPrincipal(money(t, 1_200_000), decimal(t, "0.01"), 12, domain.HalfUp)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 12 {
		t.Fatalf("len = %d, want 12", len(got))
	}
	for i, inst := range got {
		if inst.Capital != money(t, 100_000) {
			t.Fatalf("instalment %d capital = %s, want 1000.00", i+1, inst.Capital)
		}
		if want := int64(12_000 - i*1_000); inst.Interest.MinorUnits() != want {
			t.Fatalf("instalment %d interest = %d, want %d", i+1, inst.Interest.MinorUnits(), want)
		}
	}
	if sum := sumCapitals(t, got); sum != 1_200_000 {
		t.Fatalf("capital sum = %d, want 1200000", sum)
	}
}

func TestSeasonalWorkedExample(t *testing.T) {
	t.Parallel()
	got, err := Seasonal(money(t, 600_000), decimal(t, "0"), 3, domain.HalfUp, []int{1, 2, 3})
	if err != nil {
		t.Fatal(err)
	}
	want := []int64{100_000, 200_000, 300_000}
	if len(got) != len(want) {
		t.Fatalf("len = %d, want %d", len(got), len(want))
	}
	for i, capital := range want {
		if got[i].Capital != money(t, capital) {
			t.Fatalf("instalment %d capital = %s, want %d", i+1, got[i].Capital, capital)
		}
	}
	if sum := sumCapitals(t, got); sum != 600_000 {
		t.Fatalf("capital sum = %d, want 600000", sum)
	}
}

func TestSeasonalChargesInterestOnExactBalance(t *testing.T) {
	t.Parallel()
	got, err := Seasonal(money(t, 600_000), decimal(t, "0.01"), 3, domain.HalfUp, []int{1, 2, 3})
	if err != nil {
		t.Fatal(err)
	}
	wantInterest := []int64{6_000, 5_000, 3_000}
	for i, interest := range wantInterest {
		if got[i].Interest != money(t, interest) {
			t.Fatalf("instalment %d interest = %s, want %d", i+1, got[i].Interest, interest)
		}
		if got[i].Capital != money(t, int64(100_000*(i+1))) {
			t.Fatalf("instalment %d capital = %s", i+1, got[i].Capital)
		}
	}
}

func TestSeasonalAllowsZeroWeightMonth(t *testing.T) {
	t.Parallel()
	got, err := Seasonal(money(t, 400_000), decimal(t, "0"), 3, domain.HalfUp, []int{1, 0, 3})
	if err != nil {
		t.Fatal(err)
	}
	if got[1].Capital.MinorUnits() != 0 || sumCapitals(t, got) != 400_000 {
		t.Fatalf("zero-weight schedule = %+v", got)
	}
}

func TestStepUpWorkedExample(t *testing.T) {
	t.Parallel()
	got, err := StepUp(money(t, 190_000), decimal(t, "0.01"), 3, domain.HalfUp, decimal(t, "0.5"))
	if err != nil {
		t.Fatal(err)
	}
	wantCapital := []int64{40_000, 60_000, 90_000}
	wantInterest := []int64{1_900, 1_500, 900}
	for i := range got {
		if got[i].Capital != money(t, wantCapital[i]) || got[i].Interest != money(t, wantInterest[i]) {
			t.Fatalf("instalment %d = %+v, want capital %d interest %d",
				i+1, got[i], wantCapital[i], wantInterest[i])
		}
	}
	if sum := sumCapitals(t, got); sum != 190_000 {
		t.Fatalf("capital sum = %d, want 190000", sum)
	}
}

func assertScheduleShape(t *testing.T, got []Instalment, count int, minor int64) {
	t.Helper()
	if len(got) != count {
		t.Fatalf("len = %d, want %d", len(got), count)
	}
	if sum := sumCapitals(t, got); sum != minor {
		t.Fatalf("capital sum = %d, want %d", sum, minor)
	}
}

func assertNonDecreasing(t *testing.T, got []Instalment) {
	t.Helper()
	for i := 1; i < len(got); i++ {
		if got[i].Capital.MinorUnits() < got[i-1].Capital.MinorUnits() {
			t.Fatalf("instalment %d capital %s is below the previous %s",
				i+1, got[i].Capital, got[i-1].Capital)
		}
	}
}

func TestStepUpPropertyIsNonDecreasingAndSums(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(20_260_203, 53))
	roundings := []string{domain.HalfUp, domain.HalfEven}
	for trial := range 150 {
		minor := rng.Int64N(50_000_000)
		if trial%5 == 0 {
			minor = rng.Int64N(1_000)
		}
		count := 1 + rng.IntN(36)
		rate := decimal(t, fmt.Sprintf("0.%04d", rng.IntN(2_001)))
		step := decimal(t, fmt.Sprintf("0.%04d", rng.IntN(2_001)))
		rounding := roundings[rng.IntN(len(roundings))]
		got, err := StepUp(money(t, minor), rate, count, rounding, step)
		if err != nil {
			t.Fatalf("trial %d: %v", trial, err)
		}
		assertScheduleShape(t, got, count, minor)
		assertNonDecreasing(t, got)
	}
}

func randomWeights(rng *rand.Rand, count int) []int {
	weights := make([]int, count)
	total := 0
	for i := range weights {
		weights[i] = rng.IntN(4)
		total += weights[i]
	}
	if total == 0 {
		weights[rng.IntN(count)] = 1
	}
	return weights
}

func TestSeasonalPropertySumsExactly(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(20_260_204, 53))
	roundings := []string{domain.HalfUp, domain.HalfEven}
	for trial := range 140 {
		minor := rng.Int64N(50_000_000)
		if trial%5 == 0 {
			minor = rng.Int64N(1_000)
		}
		count := 1 + rng.IntN(12)
		rate := decimal(t, fmt.Sprintf("0.%04d", rng.IntN(2_001)))
		rounding := roundings[rng.IntN(len(roundings))]
		weights := randomWeights(rng, count)
		got, err := Seasonal(money(t, minor), rate, count, rounding, weights)
		if err != nil {
			t.Fatalf("trial %d: %v", trial, err)
		}
		assertScheduleShape(t, got, count, minor)
	}
}

func TestNewMethodsHonorRoundingPolicy(t *testing.T) {
	t.Parallel()
	stepEven, err := StepUp(money(t, 10), decimal(t, "0"), 2, domain.HalfEven, decimal(t, "2"))
	if err != nil {
		t.Fatal(err)
	}
	stepUp, err := StepUp(money(t, 10), decimal(t, "0"), 2, domain.HalfUp, decimal(t, "2"))
	if err != nil {
		t.Fatal(err)
	}
	if stepEven[0].Capital != money(t, 2) || stepEven[1].Capital != money(t, 8) {
		t.Fatalf("step_up half-even = %+v", stepEven)
	}
	if stepUp[0].Capital != money(t, 3) || stepUp[1].Capital != money(t, 7) {
		t.Fatalf("step_up half-up = %+v", stepUp)
	}
	seasonalEven, err := Seasonal(money(t, 5), decimal(t, "0"), 2, domain.HalfEven, []int{1, 1})
	if err != nil {
		t.Fatal(err)
	}
	seasonalUp, err := Seasonal(money(t, 5), decimal(t, "0"), 2, domain.HalfUp, []int{1, 1})
	if err != nil {
		t.Fatal(err)
	}
	if seasonalEven[0].Capital != money(t, 2) || seasonalEven[1].Capital != money(t, 3) {
		t.Fatalf("seasonal half-even = %+v", seasonalEven)
	}
	if seasonalUp[0].Capital != money(t, 3) || seasonalUp[1].Capital != money(t, 2) {
		t.Fatalf("seasonal half-up = %+v", seasonalUp)
	}
}

func TestNewMethodsPropagateInputErrors(t *testing.T) {
	t.Parallel()
	validPrincipal := money(t, 1_000)
	validRate := decimal(t, "0.01")
	cases := []struct {
		name      string
		principal domain.Money
		rate      domain.Decimal
		count     int
		rounding  string
		want      error
	}{
		{"negative principal", money(t, -1), validRate, 1, domain.HalfUp, ErrPrincipal},
		{"zero count", validPrincipal, validRate, 0, domain.HalfUp, ErrCount},
		{"missing rate", validPrincipal, domain.Decimal{}, 1, domain.HalfUp, ErrRate},
		{"unsupported rounding", validPrincipal, validRate, 1, "banker", ErrRounding},
	}
	for _, tc := range cases {
		if _, err := StepUp(tc.principal, tc.rate, tc.count, tc.rounding, decimal(t, "0.1")); !errors.Is(err, tc.want) {
			t.Fatalf("step_up %s: err = %v, want %v", tc.name, err, tc.want)
		}
		if _, err := Seasonal(tc.principal, tc.rate, tc.count, tc.rounding, []int{1}); !errors.Is(err, tc.want) {
			t.Fatalf("seasonal %s: err = %v, want %v", tc.name, err, tc.want)
		}
	}
}

func TestRejectsInvalidStepAndWeights(t *testing.T) {
	t.Parallel()
	principal := money(t, 1_000)
	rate := decimal(t, "0.01")
	if _, err := StepUp(principal, rate, 2, domain.HalfUp, domain.Decimal{}); !errors.Is(err, ErrStep) {
		t.Fatalf("missing step: err = %v, want %v", err, ErrStep)
	}
	weightCases := []struct {
		name    string
		weights []int
	}{
		{"wrong length", []int{1, 2}},
		{"negative weight", []int{1, -1, 2}},
		{"zero total", []int{0, 0, 0}},
		{"missing weights", nil},
	}
	for _, tc := range weightCases {
		if _, err := Seasonal(principal, rate, 3, domain.HalfUp, tc.weights); !errors.Is(err, ErrWeights) {
			t.Fatalf("%s: err = %v, want %v", tc.name, err, ErrWeights)
		}
	}
}

func TestZeroRateGivesEqualCapital(t *testing.T) {
	t.Parallel()
	principal := money(t, 1_000_000)
	annuity, err := Annuity(principal, decimal(t, "0"), 7, domain.HalfUp)
	if err != nil {
		t.Fatal(err)
	}
	equal, err := EqualPrincipal(principal, decimal(t, "0"), 7, domain.HalfUp)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(annuity, equal) {
		t.Fatalf("zero-rate annuity %+v differs from equal principal %+v", annuity, equal)
	}
	for i, inst := range equal {
		if inst.Interest.MinorUnits() != 0 {
			t.Fatalf("instalment %d interest = %s, want zero", i+1, inst.Interest)
		}
		if i < 6 && inst.Capital.MinorUnits() != 142_857 {
			t.Fatalf("instalment %d capital = %s, want 1428.57", i+1, inst.Capital)
		}
	}
	if equal[6].Capital.MinorUnits() != 142_858 || sumCapitals(t, equal) != 1_000_000 {
		t.Fatalf("last capital = %s, sum invalid", equal[6].Capital)
	}
}

func TestHalfEvenRounding(t *testing.T) {
	t.Parallel()
	for _, method := range []struct {
		name    string
		compute computeFunc
	}{{"annuity", Annuity}, {"equal_principal", EqualPrincipal}} {
		even, err := method.compute(money(t, 5), decimal(t, "0"), 2, domain.HalfEven)
		if err != nil {
			t.Fatal(err)
		}
		up, err := method.compute(money(t, 5), decimal(t, "0"), 2, domain.HalfUp)
		if err != nil {
			t.Fatal(err)
		}
		if even[0].Capital != money(t, 2) || even[1].Capital != money(t, 3) {
			t.Fatalf("%s half-even capitals = %+v", method.name, even)
		}
		if up[0].Capital != money(t, 3) || up[1].Capital != money(t, 2) {
			t.Fatalf("%s half-up capitals = %+v", method.name, up)
		}
	}
}

func TestSingleInstalment(t *testing.T) {
	t.Parallel()
	principal := money(t, 123_456)
	for _, compute := range methods {
		got, err := compute(principal, decimal(t, "0.02"), 1, domain.HalfUp)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got[0].Capital != principal || got[0].Interest != money(t, 2_469) {
			t.Fatalf("single instalment = %+v", got)
		}
	}
}

func TestTinyPrincipalStaysNonNegative(t *testing.T) {
	t.Parallel()
	for _, compute := range methods {
		got, err := compute(money(t, 2), decimal(t, "0.01"), 4, domain.HalfUp)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 4 || sumCapitals(t, got) != 2 {
			t.Fatalf("tiny schedule = %+v", got)
		}
	}
}

func TestCapitalSumsExactlyProperty(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(20_260_201, 53))
	roundings := []string{domain.HalfUp, domain.HalfEven}
	for trial := range 250 {
		minor := rng.Int64N(50_000_000)
		if trial%5 == 0 {
			minor = rng.Int64N(1_000)
		}
		count := 1 + rng.IntN(36)
		rate := decimal(t, fmt.Sprintf("0.%04d", rng.IntN(2_001)))
		rounding := roundings[rng.IntN(len(roundings))]
		principal := money(t, minor)
		for _, compute := range methods {
			got, err := compute(principal, rate, count, rounding)
			if err != nil {
				t.Fatalf("trial %d: %v", trial, err)
			}
			if len(got) != count {
				t.Fatalf("trial %d: len = %d, want %d", trial, len(got), count)
			}
			if sum := sumCapitals(t, got); sum != minor {
				t.Fatalf("trial %d: capital sum = %d, want %d", trial, sum, minor)
			}
		}
	}
}

func TestZeroRatePropertyGivesEqualCapital(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(20_260_202, 53))
	roundings := []string{domain.HalfUp, domain.HalfEven}
	zero := decimal(t, "0")
	for trial := range 120 {
		minor := rng.Int64N(10_000_000)
		count := 1 + rng.IntN(30)
		rounding := roundings[rng.IntN(len(roundings))]
		principal := money(t, minor)
		for _, compute := range methods {
			got, err := compute(principal, zero, count, rounding)
			if err != nil {
				t.Fatalf("trial %d: %v", trial, err)
			}
			assertZeroRateSchedule(t, got, minor, count)
		}
	}
}

func assertZeroRateSchedule(t *testing.T, got []Instalment, minor int64, count int) {
	t.Helper()
	if sum := sumCapitals(t, got); sum != minor {
		t.Fatalf("capital sum = %d, want %d", sum, minor)
	}
	for i, inst := range got {
		if inst.Interest.MinorUnits() != 0 {
			t.Fatalf("instalment %d interest = %s", i+1, inst.Interest)
		}
	}
	if count < 2 {
		return
	}
	want := got[0].Capital
	for _, inst := range got[:count-1] {
		if inst.Capital != want {
			t.Fatalf("capital %s differs from %s", inst.Capital, want)
		}
	}
}

func TestRejectsInvalidInputs(t *testing.T) {
	t.Parallel()
	validPrincipal := money(t, 1_000)
	validRate := decimal(t, "0.01")
	cases := []struct {
		name      string
		principal domain.Money
		rate      domain.Decimal
		count     int
		rounding  string
		want      error
	}{
		{"negative principal", money(t, -1), validRate, 1, domain.HalfUp, ErrPrincipal},
		{"zero count", validPrincipal, validRate, 0, domain.HalfUp, ErrCount},
		{"negative count", validPrincipal, validRate, -1, domain.HalfUp, ErrCount},
		{"missing rate", validPrincipal, domain.Decimal{}, 1, domain.HalfUp, ErrRate},
		{"unsupported rounding", validPrincipal, validRate, 1, "banker", ErrRounding},
	}
	for _, tc := range cases {
		for _, compute := range methods {
			if _, err := compute(tc.principal, tc.rate, tc.count, tc.rounding); !errors.Is(err, tc.want) {
				t.Fatalf("%s: err = %v, want %v", tc.name, err, tc.want)
			}
		}
	}
	for _, compute := range methods {
		if _, err := compute(domain.Money{}, validRate, 1, domain.HalfUp); err == nil {
			t.Fatal("zero-value principal accepted")
		}
	}
}

func TestReportsMoneyOverflow(t *testing.T) {
	t.Parallel()
	large := money(t, math.MaxInt64)
	if _, err := Annuity(large, decimal(t, "1"), 2, domain.HalfUp); err == nil {
		t.Fatal("overflowing annuity payment accepted")
	}
	if _, err := EqualPrincipal(large, decimal(t, "2"), 1, domain.HalfUp); err == nil {
		t.Fatal("overflowing interest accepted")
	}
	if _, err := StepUp(large, decimal(t, "2"), 1, domain.HalfUp, decimal(t, "0.1")); err == nil {
		t.Fatal("overflowing step_up interest accepted")
	}
	if _, err := Seasonal(large, decimal(t, "2"), 1, domain.HalfUp, []int{1}); err == nil {
		t.Fatal("overflowing seasonal interest accepted")
	}
}
