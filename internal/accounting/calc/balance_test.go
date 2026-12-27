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

func TestRefundableNetCreditOffsetsCollectableDebtAcrossTaxTypes(t *testing.T) {
	t.Parallel()
	jan := Period{janStart, janEnd}
	credit := Line{TaxType: "A", Period: jan, Side: Credit, Amount: money(t, 20_000_00), CreditLot: true}
	debt := Line{TaxType: "B", Period: jan, Side: Debit, Amount: money(t, 7_500_00)}
	book := ledger(credit, debt)
	got, err := book.RefundableNetCredit(money(t, 0))
	if err != nil || got != money(t, 12_500_00) {
		t.Fatalf("refundable net credit = %v, %v, want 12500.00", got, err)
	}
}

func TestRefundableNetCreditNeverGoesBelowZero(t *testing.T) {
	t.Parallel()
	jan := Period{janStart, janEnd}
	book := ledger(
		Line{TaxType: "A", Period: jan, Side: Credit, Amount: money(t, 5_000_00), CreditLot: true},
		Line{TaxType: "B", Period: jan, Side: Debit, Amount: money(t, 7_500_00)},
	)
	got, err := book.RefundableNetCredit(money(t, 0))
	if err != nil || got != money(t, 0) {
		t.Fatalf("refundable net credit over debt = %v, %v, want 0.00", got, err)
	}
}

func TestRefundableNetCreditIgnoresDebtUnderDisputeHold(t *testing.T) {
	t.Parallel()
	jan := Period{janStart, janEnd}
	book := ledger(
		Line{TaxType: "A", Period: jan, Side: Credit, Amount: money(t, 20_000_00), CreditLot: true},
		Line{TaxType: "B", Period: jan, Side: Debit, Amount: money(t, 7_500_00), ExcludedFromCollection: true},
	)
	if held, err := book.ExcludedDebt(); err != nil || held != money(t, 7_500_00) {
		t.Fatalf("excluded debt = %v, %v, want 7500.00", held, err)
	}
	got, err := book.RefundableNetCredit(money(t, 0))
	if err != nil || got != money(t, 20_000_00) {
		t.Fatalf("refundable net credit with disputed debt = %v, %v, want 20000.00", got, err)
	}
}

func TestRefundableNetCreditDoesNotCountSamePeriodCreditTwice(t *testing.T) {
	t.Parallel()
	jan := Period{janStart, janEnd}
	book := ledger(
		Line{TaxType: "A", Period: jan, Side: Credit, Amount: money(t, 5_000_00), CreditLot: true},
		Line{TaxType: "A", Period: jan, Side: Debit, Amount: money(t, 8_000_00)},
	)
	if got, err := book.RefundableNetCredit(money(t, 0)); err != nil || got != money(t, 0) {
		t.Fatalf("refundable net credit = %v, %v, want 0.00", got, err)
	}
	if got, err := book.CollectableArrears(); err != nil || got != money(t, 3_000_00) {
		t.Fatalf("collectable arrears = %v, %v, want 3000.00", got, err)
	}
}

func TestRefundableNetCreditExcludesReservedCredit(t *testing.T) {
	t.Parallel()
	jan := Period{janStart, janEnd}
	book := ledger(
		Line{TaxType: "A", Period: jan, Side: Credit, Amount: money(t, 20_000_00), CreditLot: true},
		Line{TaxType: "A", Period: jan, Side: Debit, Amount: money(t, 5_000_00), CreditLot: true},
		Line{TaxType: "B", Period: jan, Side: Debit, Amount: money(t, 7_500_00)},
	)
	got, err := book.RefundableNetCredit(money(t, 10_000_00))
	if err != nil || got != money(t, 0) {
		t.Fatalf("refundable net credit with reservation = %v, %v, want 0.00", got, err)
	}
	got, err = book.RefundableNetCredit(money(t, 2_000_00))
	if err != nil || got != money(t, 5_500_00) {
		t.Fatalf("refundable net credit with reservation = %v, %v, want 5500.00", got, err)
	}
}

func TestRefundableNetCreditPropertyBoundsAndExactFold(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(47, 19))
	taxes := []string{"A", "B", "C"}
	periods := []Period{{janStart, janEnd}, {"2026-02-01", "2026-02-28"}, {}}
	for trial := range 200 {
		lines, outstanding := randomCreditLots(t, rng, taxes, periods)
		lines = append(lines, randomDebtLines(t, rng, taxes, periods)...)
		spent := debitTotal(lines)
		outstanding -= spent
		reservedMinor := rng.Int64N(outstanding + 1)
		reserved := money(t, reservedMinor)
		unreserved := max(outstanding-reservedMinor, 0)
		oracle := max(unreserved-collectableOracle(lines), 0)

		book := ledger(lines...)
		before := slices.Clone(book.Lines)
		got, err := book.RefundableNetCredit(reserved)
		if err != nil {
			t.Fatalf("trial %d: %v", trial, err)
		}
		if got != money(t, oracle) || got.MinorUnits() < 0 || got.MinorUnits() > unreserved {
			t.Fatalf("trial %d: got %d, want %d, unreserved %d", trial, got.MinorUnits(), oracle, unreserved)
		}
		if !slices.Equal(before, book.Lines) {
			t.Fatalf("trial %d: calculation changed the input", trial)
		}
		checkRefundableInvariants(t, rng, lines, reserved, got)
	}
}

func checkRefundableInvariants(t *testing.T, rng *rand.Rand, lines []Line, reserved, want domain.Money) {
	t.Helper()
	before := slices.Clone(lines)
	var split []Line
	for _, line := range lines {
		if line.Amount.MinorUnits() < 2 {
			split = append(split, line)
			continue
		}
		part := 1 + rng.Int64N(line.Amount.MinorUnits()-1)
		left, right := line, line
		left.Amount, right.Amount = money(t, part), money(t, line.Amount.MinorUnits()-part)
		split = append(split, left, right)
	}
	if got, err := ledger(split...).RefundableNetCredit(reserved); err != nil || got != want {
		t.Fatalf("split changed result to %v, %v, want %v", got, err, want)
	}
	rng.Shuffle(len(lines), func(i, j int) { lines[i], lines[j] = lines[j], lines[i] })
	shuffled := slices.Clone(lines)
	if got, err := ledger(lines...).RefundableNetCredit(reserved); err != nil || got != want {
		t.Fatalf("shuffle changed result to %v, %v, want %v", got, err, want)
	}
	if !slices.Equal(shuffled, lines) {
		t.Fatal("calculation changed the shuffled input")
	}
	extra := Line{TaxType: "A", Side: Credit, Amount: money(t, 1_00), CreditLot: true}
	increased := append(slices.Clone(before), extra)
	if got, err := ledger(increased...).RefundableNetCredit(reserved); err != nil || got.MinorUnits() < want.MinorUnits() {
		t.Fatalf("more eligible credit lowered the answer to %v, %v, from %v", got, err, want)
	}
}

func randomCreditLots(t *testing.T, rng *rand.Rand, taxes []string, periods []Period) ([]Line, int64) {
	t.Helper()
	var lines []Line
	var outstanding int64
	for range 1 + rng.IntN(4) {
		amount := 2 + rng.Int64N(100_000)
		lines = append(lines, Line{TaxType: taxes[rng.IntN(len(taxes))], Period: periods[rng.IntN(len(periods))],
			Side: Credit, Amount: money(t, amount), CreditLot: true})
		outstanding += amount
	}
	spent := rng.Int64N(outstanding + 1)
	for spent > 0 {
		part := 1 + rng.Int64N(min(spent, 50_000))
		lines = append(lines, Line{TaxType: taxes[rng.IntN(len(taxes))], Period: periods[rng.IntN(len(periods))],
			Side: Debit, Amount: money(t, part), CreditLot: true})
		spent -= part
	}
	return lines, outstanding
}

func randomDebtLines(t *testing.T, rng *rand.Rand, taxes []string, periods []Period) []Line {
	t.Helper()
	var lines []Line
	for range rng.IntN(15) {
		line := Line{TaxType: taxes[rng.IntN(len(taxes))], Period: periods[rng.IntN(len(periods))],
			Side: Debit, Amount: money(t, 2+rng.Int64N(100_000))}
		if rng.IntN(2) == 0 {
			line.Side = Credit
		}
		line.ExcludedFromCollection = rng.IntN(5) == 0
		lines = append(lines, line)
	}
	return lines
}

func debitTotal(lines []Line) int64 {
	var total int64
	for _, line := range lines {
		if line.Side == Debit && line.CreditLot {
			total += line.Amount.MinorUnits()
		}
	}
	return total
}

// collectableOracle sums positive period balances over the lines that are
// collected, excluding credit lots so a credit cannot reduce debt twice.
func collectableOracle(lines []Line) int64 {
	type key struct {
		taxType string
		period  Period
	}
	balances := make(map[key]int64)
	for _, line := range lines {
		if line.CreditLot || line.ExcludedFromCollection || line.Period == (Period{}) {
			continue
		}
		k := key{line.TaxType, line.Period}
		if line.Side == Debit {
			balances[k] += line.Amount.MinorUnits()
		} else {
			balances[k] -= line.Amount.MinorUnits()
		}
	}
	var total int64
	for _, balance := range balances {
		total += max(balance, 0)
	}
	return total
}

func TestRefundableNetCreditRejectsInvalidInputs(t *testing.T) {
	t.Parallel()
	book := ledger(Line{TaxType: "A", Side: Credit, Amount: money(t, 1), CreditLot: true})
	other, err := domain.NewMoney("YYY", 2, 0)
	if err != nil {
		t.Fatal(err)
	}
	negative, err := domain.NewMoney(currency, 2, -1)
	if err != nil {
		t.Fatal(err)
	}
	for _, reserved := range []domain.Money{other, negative} {
		if _, err := book.RefundableNetCredit(reserved); err == nil {
			t.Errorf("accepted reserved credit %v", reserved)
		}
	}
	for _, bad := range []Ledger{
		{},
		ledger(Line{TaxType: "A", Side: Debit, Amount: money(t, 0), CreditLot: true}),
		ledger(Line{TaxType: "A", Side: "unknown", Amount: money(t, 1), CreditLot: true}),
		ledger(Line{TaxType: "A", Side: Credit, Amount: other, CreditLot: true}),
	} {
		if _, err := bad.RefundableNetCredit(money(t, 0)); err == nil {
			t.Errorf("accepted invalid ledger for refundable credit %+v", bad)
		}
	}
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
