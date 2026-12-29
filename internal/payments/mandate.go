package payments

import (
	"slices"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

const mandateStateAccepted = "accepted"

// activeMandate reports whether any accepted mandate covers now's statutory
// day. When taxType is set, a mandate limited to other tax types does not
// cover it.
func activeMandate(mandates []AccountMandate, taxType string, pack *countrypack.Pack, now time.Time) bool {
	day := countrypack.StatutoryDay(pack, now)
	for _, mandate := range mandates {
		if mandate.State != mandateStateAccepted || mandate.ValidFrom == "" || day < mandate.ValidFrom {
			continue
		}
		if mandate.ValidUntil != "" && day >= mandate.ValidUntil {
			continue
		}
		if taxType != "" && len(mandate.TaxTypes) > 0 && !slices.Contains(mandate.TaxTypes, taxType) {
			continue
		}
		return true
	}
	return false
}
