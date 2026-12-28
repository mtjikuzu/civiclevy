package accounting

import (
	"math"
	"math/big"
	"slices"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting/charge"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

// refundInterestSpan orders dated intervals and returns their total inclusive
// days. Intervals share no calendar day; invalid dates or overlaps fail closed.
func refundInterestSpan(rows []paymentcontract.RefundInterestInterval) ([]paymentcontract.RefundInterestInterval, int, string, string, error) {
	if len(rows) == 0 {
		return nil, 0, "", "", domain.ErrMalformedPayload
	}
	ordered := slices.Clone(rows)
	slices.SortFunc(ordered, func(a, b paymentcontract.RefundInterestInterval) int {
		if c := strings.Compare(a.From, b.From); c != 0 {
			return c
		}
		return strings.Compare(a.To, b.To)
	})
	var total int64
	for i, row := range ordered {
		from, err := time.Parse(time.DateOnly, row.From)
		if err != nil {
			return nil, 0, "", "", domain.ErrMalformedPayload
		}
		to, err := time.Parse(time.DateOnly, row.To)
		if err != nil || to.Before(from) {
			return nil, 0, "", "", domain.ErrMalformedPayload
		}
		if i > 0 && row.From <= ordered[i-1].To {
			return nil, 0, "", "", domain.ErrMalformedPayload
		}
		total += to.Unix()/86400 - from.Unix()/86400 + 1
		if total > math.MaxInt32 {
			return nil, 0, "", "", domain.ErrMalformedPayload
		}
	}
	return ordered, int(total), ordered[0].From, ordered[len(ordered)-1].To, nil
}

// refundInterestAmount sums each interval day at the pack rate in force,
// in exact fractions, and rounds the total once at pack scale.
func refundInterestAmount(pack *countrypack.Pack, principal int64, rows []paymentcontract.RefundInterestInterval) (domain.Money, error) {
	if pack == nil || principal < 0 {
		return domain.Money{}, domain.ErrMalformedPayload
	}
	ordered, _, first, last, err := refundInterestSpan(rows)
	if err != nil {
		return domain.Money{}, err
	}
	if !packCoversRefundInterest(pack, first, last) {
		return domain.Money{}, countrypack.ErrMissingPolicy
	}
	zero, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, 0)
	if err != nil {
		return domain.Money{}, err
	}
	total, err := refundInterestTotal(pack, principal, ordered)
	if err != nil {
		return domain.Money{}, err
	}
	return zero.RoundMinorUnits(total, pack.Rounding)
}

func packCoversRefundInterest(pack *countrypack.Pack, first, last string) bool {
	if pack.ValidFrom != "" && first < pack.ValidFrom {
		return false
	}
	if pack.ValidUntil != "" && last > pack.ValidUntil {
		return false
	}
	return true
}

func refundInterestTotal(pack *countrypack.Pack, principal int64, ordered []paymentcontract.RefundInterestInterval) (*big.Rat, error) {
	count := charge.DayCount(pack.Accounting.Interest.DayCount)
	total := new(big.Rat)
	for _, row := range ordered {
		from, _ := time.Parse(time.DateOnly, row.From)
		to, _ := time.Parse(time.DateOnly, row.To)
		for day := from; !day.After(to); day = day.AddDate(0, 0, 1) {
			if err := addRefundInterestDay(pack, count, principal, day, total); err != nil {
				return nil, err
			}
		}
	}
	return total, nil
}

func addRefundInterestDay(pack *countrypack.Pack, count charge.DayCount, principal int64, day time.Time, total *big.Rat) error {
	annual, err := refundInterestDayRate(pack, day.Format(time.DateOnly))
	if err != nil {
		return err
	}
	fraction, err := count.DayFraction(day)
	if err != nil {
		return err
	}
	term := new(big.Rat).SetInt64(principal)
	term.Mul(term, annual)
	term.Mul(term, fraction)
	total.Add(total, term)
	return nil
}

func refundInterestDayRate(pack *countrypack.Pack, day string) (*big.Rat, error) {
	row, err := pack.Accounting.Refunds.InterestRates.Lookup(pack, day)
	if err != nil {
		return nil, err
	}
	annual, ok := new(big.Rat).SetString(row.Value.String())
	if !ok {
		return nil, charge.ErrInterestRate
	}
	return annual, nil
}
