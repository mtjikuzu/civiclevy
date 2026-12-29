package countrypack

import (
	"math/big"
	"slices"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	settingPaymentsTouristRefunds          = "payments.touristRefunds"
	settingTouristRefundMinimumSpend       = settingPaymentsTouristRefunds + ".minimumSpend"
	settingTouristRefundExitWindowDays     = settingPaymentsTouristRefunds + ".exitWindowDays"
	settingTouristRefundInspectionValue    = settingPaymentsTouristRefunds + ".inspectionValue"
	settingTouristRefundPayoutModes        = settingPaymentsTouristRefunds + ".payoutModes"
	settingTouristRefundCashCap            = settingPaymentsTouristRefunds + ".cashCap"
	settingTouristRefundResidencyRuleKinds = settingPaymentsTouristRefunds + ".residencyRuleKinds"
	settingTouristRefundCommission         = settingPaymentsTouristRefunds + ".maximumOperatorCommission"
)

// Tourist refund payout modes accepted by the pack.
const (
	TouristRefundPayoutCard         = "card"
	TouristRefundPayoutBankTransfer = "bank_transfer"
	TouristRefundPayoutCashDesk     = "cash_desk"
	TouristRefundPayoutOperator     = "operator"
)

// Generic residency rule kinds that can make a traveller eligible.
const (
	TouristRefundResidencyNonResident     = "non_resident"
	TouristRefundResidencyForeignNational = "foreign_national"
)

var touristRefundPayoutModes = map[string]bool{
	TouristRefundPayoutCard:         true,
	TouristRefundPayoutBankTransfer: true,
	TouristRefundPayoutCashDesk:     true,
	TouristRefundPayoutOperator:     true,
}

// TouristRefundsPolicy configures tourist refund eligibility, inspection and
// payout limits.
type TouristRefundsPolicy struct {
	MinimumSpend       string   `json:"minimumSpend"`
	ExitWindowDays     int      `json:"exitWindowDays"`
	InspectionValue    string   `json:"inspectionValue"`
	PayoutModes        []string `json:"payoutModes"`
	CashCap            string   `json:"cashCap,omitempty"`
	ResidencyRuleKinds []string `json:"residencyRuleKinds"`
	// MaximumOperatorCommission is a share of the refund, so "0.10" is ten percent.
	MaximumOperatorCommission domain.Decimal `json:"maximumOperatorCommission"`
}

func (p *Pack) checkPaymentsTouristRefunds() error {
	return p.Payments.TouristRefunds.validate(p)
}

func (t TouristRefundsPolicy) validate(p *Pack) error {
	if err := t.checkAmounts(p); err != nil {
		return err
	}
	if t.ExitWindowDays < 1 {
		return invalid(settingTouristRefundExitWindowDays, reasonImpossibleRange)
	}
	if err := t.checkPayoutModes(); err != nil {
		return err
	}
	if err := t.checkCashCap(p); err != nil {
		return err
	}
	if err := t.checkResidencyRuleKinds(); err != nil {
		return err
	}
	return t.checkOperatorCommission()
}

func (t TouristRefundsPolicy) checkAmounts(p *Pack) error {
	if !t.positiveMoney(p, t.MinimumSpend) {
		return invalid(settingTouristRefundMinimumSpend, reasonInvalidThreshold)
	}
	if !t.positiveMoney(p, t.InspectionValue) {
		return invalid(settingTouristRefundInspectionValue, reasonInvalidThreshold)
	}
	return nil
}

func (TouristRefundsPolicy) positiveMoney(p *Pack, amount string) bool {
	minor, err := p.MoneyMinor(amount)
	return err == nil && minor > 0
}

func (t TouristRefundsPolicy) checkPayoutModes() error {
	if len(t.PayoutModes) == 0 {
		return invalid(settingTouristRefundPayoutModes, reasonMissingCode)
	}
	seen := make(map[string]bool, len(t.PayoutModes))
	for _, mode := range t.PayoutModes {
		if !touristRefundPayoutModes[mode] {
			return invalid(settingTouristRefundPayoutModes, "unknown payout mode")
		}
		if seen[mode] {
			return invalid(settingTouristRefundPayoutModes, reasonDuplicateCode)
		}
		seen[mode] = true
	}
	return nil
}

func (t TouristRefundsPolicy) checkCashCap(p *Pack) error {
	hasCashDesk := slices.Contains(t.PayoutModes, TouristRefundPayoutCashDesk)
	if t.CashCap == "" {
		if hasCashDesk {
			return invalid(settingTouristRefundCashCap, "cash_desk payout mode requires a cash cap")
		}
		return nil
	}
	if !t.positiveMoney(p, t.CashCap) {
		return invalid(settingTouristRefundCashCap, reasonInvalidThreshold)
	}
	if !hasCashDesk {
		return invalid(settingTouristRefundCashCap, "requires "+settingTouristRefundPayoutModes)
	}
	return nil
}

func (t TouristRefundsPolicy) checkResidencyRuleKinds() error {
	if len(t.ResidencyRuleKinds) == 0 {
		return invalid(settingTouristRefundResidencyRuleKinds, reasonMissingCode)
	}
	seen := make(map[string]bool, len(t.ResidencyRuleKinds))
	for _, kind := range t.ResidencyRuleKinds {
		if !lowerCodePattern.MatchString(kind) {
			return invalid(settingTouristRefundResidencyRuleKinds, "invalid residency rule kind")
		}
		if seen[kind] {
			return invalid(settingTouristRefundResidencyRuleKinds, reasonDuplicateCode)
		}
		seen[kind] = true
	}
	return nil
}

func (t TouristRefundsPolicy) checkOperatorCommission() error {
	raw := t.MaximumOperatorCommission.String()
	if raw == "" {
		return invalid(settingTouristRefundCommission, "missing commission cap")
	}
	rate, ok := new(big.Rat).SetString(raw)
	one := big.NewRat(1, 1)
	if !ok || rate.Cmp(one) > 0 {
		return invalid(settingTouristRefundCommission, reasonImpossibleRange)
	}
	return nil
}
