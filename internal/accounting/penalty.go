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
	penalty, ok := penaltyFor(p, kind)
	if !ok {
		return charge.Result{}, countrypack.ErrMissingPolicy
	}
	return penalty.Calculate(facts)
}

func penaltyFor(p *countrypack.Pack, kind string) (charge.Penalty, bool) {
	for _, policy := range p.Accounting.Penalties {
		if policy.Kind != kind {
			continue
		}
		return charge.Penalty{
			Rule: policy.PenaltyRule, Currency: p.Currency, Scale: p.FractionalDigits, Rounding: p.Rounding,
			RateOn: func(day string) (domain.Decimal, error) {
				row, err := policy.Rates.Lookup(p, day)
				return row.Value, err
			},
		}, true
	}
	return charge.Penalty{}, false
}
