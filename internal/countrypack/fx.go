package countrypack

import "github.com/mtjikuzu/civiclevy/internal/domain"

// FXPolicy quotes ledger units per foreign unit for individual value dates.
// Unlike a continuous dated table, a missing day has no applicable rate.
type FXPolicy struct {
	Rates     map[string]map[string]domain.Decimal `json:"rates"`
	Tolerance domain.Decimal                       `json:"tolerance"`
}

func (fx FXPolicy) validate(p *Pack) error {
	if _, err := p.MoneyMinor(fx.Tolerance.String()); err != nil {
		return invalid("accounting.fx.tolerance", reasonInvalidThreshold)
	}
	const setting = "accounting.fx.rates"
	for currency, quotes := range fx.Rates {
		if !validDetailCode(currency) || currency == p.Currency {
			return invalid(setting, "expected a foreign currency")
		}
		for day, rate := range quotes {
			if !validDay(day) || !p.dateWithinValidity(day) || !rate.IsPositive() {
				return invalid(setting, "invalid quote for "+currency+" on "+day)
			}
		}
	}
	return nil
}
