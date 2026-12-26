package calc

import (
	"math"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	currency = "XXX"
	janStart = "2026-01-01"
	janEnd   = "2026-01-31"
)

func money(t *testing.T, minor int64) domain.Money {
	t.Helper()
	m, err := domain.NewMoney(currency, 2, minor)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func ledger(lines ...Line) Ledger {
	return Ledger{Currency: currency, Scale: 2, Lines: lines}
}

func TestCreditOnlyPeriodContributesZeroArrears(t *testing.T) {
	t.Parallel()
	jan := Period{janStart, janEnd}
	book := ledger(Line{TaxType: "A", Period: jan, Side: Credit, Amount: money(t, 300_00)})
	balance, err := book.PeriodBalance("A", jan)
	if err != nil || balance != money(t, -300_00) {
		t.Fatalf("period balance = %v, %v", balance, err)
	}
	arrears, err := book.CollectableArrears()
	if err != nil || arrears != money(t, 0) {
		t.Fatalf("arrears = %v, %v", arrears, err)
	}
}

func TestArrearsNetEligibleLinesWithinEachTaxTypeAndPeriod(t *testing.T) {
	t.Parallel()
	jan := Period{janStart, janEnd}
	quarter := Period{janStart, "2026-03-31"}
	book := ledger(
		Line{TaxType: "A", Period: jan, Side: Debit, Amount: money(t, 100)},
		Line{TaxType: "A", Period: jan, Side: Credit, Amount: money(t, 30)},
		Line{TaxType: "A", Period: jan, Side: Debit, Amount: money(t, 50), ExcludedFromCollection: true},
		Line{TaxType: "A", Period: jan, Side: Credit, Amount: money(t, 10), ExcludedFromCollection: true},
		Line{TaxType: "A", Period: quarter, Side: Credit, Amount: money(t, 300)},
		Line{TaxType: "A", Side: Credit, Amount: money(t, 80)},
		Line{TaxType: "A", Side: Debit, Amount: money(t, 20)},
		Line{TaxType: "B", Period: jan, Side: Credit, Amount: money(t, 200)},
		Line{TaxType: "B", Period: quarter, Side: Debit, Amount: money(t, 25)},
	)
	got, err := book.CollectableArrears()
	if err != nil || got != money(t, 95) {
		t.Fatalf("arrears = %v, %v, want 0.95", got, err)
	}
	net, err := book.ConsolidatedBalance()
	if err != nil || net != money(t, -425) {
		t.Fatalf("consolidated balance = %v, %v, want -4.25", net, err)
	}
}

func TestTaxTypeBalanceEqualsPeriodsPlusUnassignedCreditUnderSplitsAndPermutations(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(35, 19))
	taxes := []string{"A", "B", "C"}
	periods := []Period{{janStart, janEnd}, {"2026-02-01", "2026-02-28"}}
	for trial := range 200 {
		var lines, split []Line
		unassigned := make(map[string]int64)
		for range rng.IntN(30) {
			amount := 2 + rng.Int64N(100_000)
			line := Line{TaxType: taxes[rng.IntN(len(taxes))], Side: Credit, Amount: money(t, amount)}
			if p := rng.IntN(len(periods) + 1); p == len(periods) {
				unassigned[line.TaxType] -= amount
			} else {
				line.Period = periods[p]
				line.ExcludedFromCollection = rng.IntN(4) == 0
				if rng.IntN(2) == 0 {
					line.Side = Debit
				}
			}
			lines = append(lines, line)
			left, right := line, line
			part := 1 + rng.Int64N(amount-1)
			left.Amount, right.Amount = money(t, part), money(t, amount-part)
			split = append(split, left, right)
		}
		check := func(input []Line) []int64 {
			return checkBalances(t, ledger(input...), taxes, periods, unassigned)
		}
		want := check(lines)
		if got := check(split); !slices.Equal(got, want) {
			t.Fatalf("trial %d: split changed %v to %v", trial, want, got)
		}
		rng.Shuffle(len(lines), func(i, j int) { lines[i], lines[j] = lines[j], lines[i] })
		if got := check(lines); !slices.Equal(got, want) {
			t.Fatalf("trial %d: shuffle changed %v to %v", trial, want, got)
		}
	}
}

func checkBalances(t *testing.T, book Ledger, taxes []string, periods []Period, unassigned map[string]int64) []int64 {
	t.Helper()
	before := slices.Clone(book.Lines)
	var results []int64
	var total int64
	for _, tax := range taxes {
		want := unassigned[tax]
		for _, period := range periods {
			net, err := book.PeriodBalance(tax, period)
			if err != nil {
				t.Fatal(err)
			}
			want += net.MinorUnits()
			results = append(results, net.MinorUnits())
		}
		got, err := book.TaxTypeBalance(tax)
		if err != nil || got != money(t, want) {
			t.Fatalf("tax %s = %v, %v, want %d minor units", tax, got, err, want)
		}
		total += got.MinorUnits()
		results = append(results, got.MinorUnits())
	}
	net, err := book.ConsolidatedBalance()
	if err != nil || net != money(t, total) {
		t.Fatalf("consolidated = %v, %v, want %d minor units", net, err, total)
	}
	arrears, err := book.CollectableArrears()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(before, book.Lines) {
		t.Fatal("calculation changed the input")
	}
	return append(results, net.MinorUnits(), arrears.MinorUnits())
}

func TestBalanceChecksRangeOnlyAfterNetting(t *testing.T) {
	t.Parallel()
	line := Line{TaxType: "A", Period: Period{janStart, janEnd}, Side: Debit, Amount: money(t, math.MaxInt64)}
	offset := line
	offset.Side = Credit
	book := ledger(line, line, offset)
	for _, calculate := range []func() (domain.Money, error){book.ConsolidatedBalance, book.CollectableArrears} {
		got, err := calculate()
		if err != nil || got != line.Amount {
			t.Fatalf("net after cancellation = %v, %v", got, err)
		}
	}
	overflow := ledger(line, line)
	if _, err := overflow.ConsolidatedBalance(); err == nil {
		t.Fatal("accepted overflowing balance")
	}
	if _, err := overflow.CollectableArrears(); err == nil {
		t.Fatal("accepted overflowing arrears")
	}
}

func TestInvalidBalanceInputs(t *testing.T) {
	t.Parallel()
	other, err := domain.NewMoney("YYY", 2, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, book := range []Ledger{
		{},
		ledger(Line{TaxType: "A", Side: Debit, Amount: other}),
		ledger(Line{TaxType: "A", Side: Debit, Amount: money(t, 0)}),
		ledger(Line{TaxType: "A", Side: "unknown", Amount: money(t, 1)}),
	} {
		if _, err := book.ConsolidatedBalance(); err == nil {
			t.Errorf("accepted invalid ledger %+v", book)
		}
		if _, err := book.CollectableArrears(); err == nil {
			t.Errorf("accepted invalid ledger for arrears %+v", book)
		}
	}
}
