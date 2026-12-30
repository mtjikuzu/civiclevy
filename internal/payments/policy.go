package payments

import "github.com/mtjikuzu/civiclevy/internal/countrypack"

// Payment reference scheme kinds configured by the pack.
const (
	ReferenceKindISO11649      = countrypack.ReferenceKindISO11649
	ReferenceKindDomesticMod97 = countrypack.ReferenceKindDomesticMod97
)

// Payment order kinds configured by the pack.
const (
	OrderKindLiability = countrypack.OrderKindLiability
	OrderKindComposed  = countrypack.OrderKindComposed
	OrderKindPlan      = countrypack.OrderKindPlan
	OrderKindAdvance   = countrypack.OrderKindAdvance
	OrderKindAccount   = countrypack.OrderKindAccount
	OrderKindNonTax    = countrypack.OrderKindNonTax
)

// Payment order amount rules configured by the pack.
const (
	AmountRuleExact          = countrypack.AmountRuleExact
	AmountRulePartialAllowed = countrypack.AmountRulePartialAllowed
	AmountRuleOpen           = countrypack.AmountRuleOpen
)
