package countrypack

import "github.com/mtjikuzu/civiclevy/internal/domain"

const penaltiesSetting = "accounting.penalties"

// PenaltyPolicy supplies one dated rate schedule per penalty kind.
type PenaltyPolicy struct {
	domain.PenaltyRule
	Kind  string                     `json:"kind"`
	Rates DatedTable[domain.Decimal] `json:"rates"`
}

func (p *Pack) checkPenalties() error {
	policies := p.Accounting.Penalties
	if len(policies) == 0 {
		return invalid(penaltiesSetting, "missing penalty policies")
	}
	if err := unique(penaltiesSetting, policies, func(r PenaltyPolicy) string { return r.Kind }); err != nil {
		return err
	}
	for _, policy := range policies {
		if !validDetailCode(policy.Kind) {
			return invalid(penaltiesSetting, "invalid penalty kind")
		}
		setting := penaltiesSetting + "." + policy.Kind
		if err := policy.Validate(p.FractionalDigits); err != nil {
			return invalid(setting, err.Error())
		}
		if err := policy.Rates.validate(p, setting+".rates"); err != nil {
			return err
		}
		for _, row := range policy.Rates {
			if row.Value.String() == "" {
				return invalid(setting, "missing penalty rate")
			}
		}
	}
	return nil
}
