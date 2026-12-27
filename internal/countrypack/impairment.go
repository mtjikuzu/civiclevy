package countrypack

import (
	"math/big"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const impairmentSetting = "accounting.impairment"

// ImpairmentPolicy sets the allowance rate for collectable arrears by age band.
type ImpairmentPolicy struct {
	AgeBands []ImpairmentBand `json:"ageBands"`
}

// ImpairmentBand covers arrears at least FromDays old and younger than the
// next band's FromDays. Rate is the share of that band's arrears, so "0.50"
// is fifty percent.
type ImpairmentBand struct {
	FromDays int            `json:"fromDays"`
	Rate     domain.Decimal `json:"rate"`
}

func (p ImpairmentPolicy) validate() error {
	const setting = impairmentSetting + ".ageBands"
	if len(p.AgeBands) == 0 {
		return invalid(setting, reasonMissingCode)
	}
	one := big.NewRat(1, 1)
	for i, band := range p.AgeBands {
		if band.FromDays < 0 {
			return invalid(setting, reasonImpossibleRange)
		}
		if i == 0 && band.FromDays != 0 {
			return invalid(setting, reasonInvalidThreshold)
		}
		if i > 0 && band.FromDays <= p.AgeBands[i-1].FromDays {
			return invalid(setting, reasonUnorderedThresholds)
		}
		rate, ok := new(big.Rat).SetString(band.Rate.String())
		if !ok || rate.Cmp(one) > 0 {
			return invalid(setting, reasonImpossibleRange)
		}
	}
	return nil
}
