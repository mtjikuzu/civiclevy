package accounting

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting/charge"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

func datedInterestPack(t *testing.T) *countrypack.Pack {
	t.Helper()
	pack, err := countrypack.Default(clock.NewFixedClock(time.Date(2026, 2, 16, 12, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatal(err)
	}
	return pack
}

func interestInterval(from, to string) paymentcontract.RefundInterestInterval {
	return paymentcontract.RefundInterestInterval{From: from, To: to}
}

func TestRefundInterestSpanOrdersAndCountsIntervals(t *testing.T) {
	t.Parallel()
	ordered, days, first, last, err := refundInterestSpan([]paymentcontract.RefundInterestInterval{
		interestInterval("2026-02-10", "2026-02-12"),
		interestInterval("2026-02-06", "2026-02-07"),
	})
	want := []paymentcontract.RefundInterestInterval{
		interestInterval("2026-02-06", "2026-02-07"),
		interestInterval("2026-02-10", "2026-02-12"),
	}
	if err != nil || days != 5 || first != "2026-02-06" || last != "2026-02-12" || !slices.Equal(ordered, want) {
		t.Fatalf("span = %+v days=%d %s..%s, err=%v", ordered, days, first, last, err)
	}
	for _, rows := range [][]paymentcontract.RefundInterestInterval{
		nil,
		{interestInterval("2026-02-06", "2026-02-05")},
		{interestInterval("2026-02-30", "2026-03-01")},
		{interestInterval("2026-02-06", "2026-02-30")},
		{interestInterval("2026-02-06", "2026-02-08"), interestInterval("2026-02-08", "2026-02-09")},
	} {
		if _, _, _, _, err := refundInterestSpan(rows); !errors.Is(err, domain.ErrMalformedPayload) {
			t.Errorf("span %+v = %v", rows, err)
		}
	}
}

func TestRefundInterestAmountSumsExactDailyFractions(t *testing.T) {
	t.Parallel()
	early := func(t *testing.T) domain.Decimal { return rateDecimal(t, "0.10") }
	late := func(t *testing.T) domain.Decimal { return rateDecimal(t, "0.12") }
	for _, tc := range []struct {
		name      string
		principal int64
		intervals []paymentcontract.RefundInterestInterval
		rates     countrypack.DatedTable[domain.Decimal]
		dayCount  string
		rounding  string
		want      string
	}{
		{"one interval of five days", 12500_00, []paymentcontract.RefundInterestInterval{interestInterval("2026-02-06", "2026-02-10")},
			countrypack.DatedTable[domain.Decimal]{{ID: "flat", From: "2026-01-01", Value: early(t)}}, "act_365", domain.HalfUp, "17.12"},
		{"two intervals with a rate change", 12500_00, []paymentcontract.RefundInterestInterval{
			interestInterval("2026-02-06", "2026-02-07"), interestInterval("2026-02-08", "2026-02-09"),
		}, countrypack.DatedTable[domain.Decimal]{
			{ID: "early", From: "2026-01-01", Until: "2026-02-08", Value: early(t)},
			{ID: "late", From: "2026-02-08", Value: late(t)},
		}, "act_365", domain.HalfUp, "15.07"},
		{"rate change inside one interval", 12500_00, []paymentcontract.RefundInterestInterval{interestInterval("2026-02-06", "2026-02-09")},
			countrypack.DatedTable[domain.Decimal]{
				{ID: "early", From: "2026-01-01", Until: "2026-02-08", Value: early(t)},
				{ID: "late", From: "2026-02-08", Value: late(t)},
			}, "act_365", domain.HalfUp, "15.07"},
		{"seven days rounds once", 12500_00, []paymentcontract.RefundInterestInterval{interestInterval("2026-02-04", "2026-02-10")},
			countrypack.DatedTable[domain.Decimal]{{ID: "flat", From: "2026-01-01", Value: early(t)}}, "act_365", domain.HalfUp, "23.97"},
		{"act 360", 12500_00, []paymentcontract.RefundInterestInterval{interestInterval("2026-02-06", "2026-02-07")},
			countrypack.DatedTable[domain.Decimal]{{ID: "flat", From: "2026-01-01", Value: early(t)}}, "act_360", domain.HalfUp, "6.94"},
		{"exact half rounds half up", 365, []paymentcontract.RefundInterestInterval{interestInterval("2026-02-06", "2026-02-10")},
			countrypack.DatedTable[domain.Decimal]{{ID: "flat", From: "2026-01-01", Value: early(t)}}, "act_365", domain.HalfUp, "0.01"},
		{"exact half rounds half even", 365, []paymentcontract.RefundInterestInterval{interestInterval("2026-02-06", "2026-02-10")},
			countrypack.DatedTable[domain.Decimal]{{ID: "flat", From: "2026-01-01", Value: early(t)}}, "act_365", domain.HalfEven, "0.00"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pack := datedInterestPack(t)
			pack.Accounting.Refunds.InterestRates = tc.rates
			pack.Accounting.Interest.DayCount = tc.dayCount
			pack.Rounding = tc.rounding
			got, err := refundInterestAmount(pack, tc.principal, tc.intervals)
			if err != nil || got.String() != tc.want {
				t.Fatalf("interest = %s, %v, want %s", got.String(), err, tc.want)
			}
		})
	}
}

func TestRefundInterestAmountRejectsInvalidPolicyAndIntervals(t *testing.T) {
	t.Parallel()
	pack := datedInterestPack(t)
	valid := []paymentcontract.RefundInterestInterval{interestInterval("2026-02-06", "2026-02-10")}
	if _, err := refundInterestAmount(nil, 100, valid); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("nil pack = %v", err)
	}
	if _, err := refundInterestAmount(pack, -1, valid); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("negative principal = %v", err)
	}
	for _, tc := range []struct {
		name      string
		principal int64
		intervals []paymentcontract.RefundInterestInterval
		mutate    func(*countrypack.Pack)
		want      error
	}{
		{"empty intervals", 100, nil, nil, domain.ErrMalformedPayload},
		{"overlap", 100, []paymentcontract.RefundInterestInterval{interestInterval("2026-02-06", "2026-02-08"), interestInterval("2026-02-08", "2026-02-10")}, nil, domain.ErrMalformedPayload},
		{"before pack", 100, []paymentcontract.RefundInterestInterval{interestInterval("2025-12-31", "2026-01-01")}, nil, countrypack.ErrMissingPolicy},
		{"after pack", 100, []paymentcontract.RefundInterestInterval{interestInterval("2036-01-01", "2036-01-02")}, nil, countrypack.ErrMissingPolicy},
		{"missing rate", 100, valid, func(p *countrypack.Pack) {
			p.Accounting.Refunds.InterestRates = countrypack.DatedTable[domain.Decimal]{{ID: "late", From: "2026-02-08", Value: rateDecimal(t, "0.10")}}
		}, countrypack.ErrMissingPolicy},
		{"invalid rate", 100, valid, func(p *countrypack.Pack) {
			p.Accounting.Refunds.InterestRates = countrypack.DatedTable[domain.Decimal]{{ID: "flat", From: "2026-01-01"}}
		}, charge.ErrInterestRate},
		{"invalid day count", 100, valid, func(p *countrypack.Pack) { p.Accounting.Interest.DayCount = "unknown" }, charge.ErrDayCount},
		{"invalid currency", 100, valid, func(p *countrypack.Pack) { p.Currency = "" }, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			current := *pack
			current.Accounting.Refunds.InterestRates = slices.Clone(pack.Accounting.Refunds.InterestRates)
			if tc.mutate != nil {
				tc.mutate(&current)
			}
			_, err := refundInterestAmount(&current, tc.principal, tc.intervals)
			if (tc.want == nil && err == nil) || (tc.want != nil && !errors.Is(err, tc.want)) {
				t.Fatalf("interest error = %v, want %v", err, tc.want)
			}
		})
	}
}
