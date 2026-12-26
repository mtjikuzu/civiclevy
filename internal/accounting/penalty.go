package accounting

import (
	"github.com/mtjikuzu/civiclevy/internal/accounting/charge"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// CalculatePenalty evaluates a penalty within one validated pack edition.
func CalculatePenalty(p *countrypack.Pack, kind string, facts charge.Facts) (charge.Result, error) {
	if facts.From < p.ValidFrom || facts.Through > p.ValidUntil {
		return charge.Result{}, countrypack.ErrMissingPolicy
	}
	for _, policy := range p.Accounting.Penalties {
		if policy.Kind != kind {
			continue
		}
		penalty := charge.Penalty{
			Rule: policy.PenaltyRule, Currency: p.Currency, Scale: p.FractionalDigits, Rounding: p.Rounding,
			RateOn: func(day string) (domain.Decimal, error) {
				row, err := policy.Rates.Lookup(p, day)
				return row.Value, err
			},
		}
		return penalty.Calculate(facts)
	}
	return charge.Result{}, countrypack.ErrMissingPolicy
}
