package countrypack

import (
	"fmt"
	"strings"
)

// PaymentsPolicy is the Payments section of a country pack. Feature settings
// are added by the items that own them.
type PaymentsPolicy struct {
	VerificationDeposit VerificationDepositPolicy `json:"verificationDeposit"`
	// Approvals maps reviewed Payments target kinds to their schedules.
	Approvals map[string]ApprovalSchedule `json:"approvals,omitempty"`
	// RevenueCodes maps non-tax revenue codes to active general-ledger revenue leaves.
	RevenueCodes map[string]string `json:"revenueCodes,omitempty"`
	// Risk configures the payments.risk rule weights, thresholds and windows.
	Risk PaymentsRiskPolicy `json:"risk"`
	// Channels configures the payment channels available in the edition.
	Channels []PaymentChannel `json:"channels,omitempty"`
	// ChannelReplacementOverlapDays bounds the days a replacement channel may
	// overlap the channel it replaces.
	ChannelReplacementOverlapDays int `json:"channelReplacementOverlapDays,omitempty"`
}

// VerificationDepositPolicy bounds the small deposits paid to verify a payout account.
type VerificationDepositPolicy struct {
	MaxAmount string `json:"maxAmount"`
}

func (p *Pack) checkPayments() error {
	if _, err := p.VerificationDepositMaxMinor(); err != nil {
		return invalid("payments.verificationDeposit.maxAmount", reasonInvalidThreshold)
	}
	if err := p.checkRevenueCodes(); err != nil {
		return err
	}
	if err := p.checkPaymentsRisk(); err != nil {
		return err
	}
	if err := p.checkPaymentsApprovals(); err != nil {
		return err
	}
	return p.checkPaymentChannels()
}

func (p *Pack) checkRevenueCodes() error {
	const setting = "payments.revenueCodes"
	for code, accountCode := range p.Payments.RevenueCodes {
		if !validDetailCode(code) || strings.ContainsAny(code, " \t\r\n") {
			return invalid(setting, "invalid revenue code")
		}
		account := p.chartAccount(accountCode)
		if !account.postable() || account.Class != "revenue" || account.TaxpayerLevel {
			return invalid(setting, "revenue code must name an active general-ledger revenue leaf")
		}
	}
	return nil
}

func (p *Pack) chartAccount(code string) *ChartAccount {
	for i := range p.Accounting.Chart {
		if p.Accounting.Chart[i].Code == code {
			return &p.Accounting.Chart[i]
		}
	}
	return nil
}

// RevenueAccount returns the chart account configured for a non-tax revenue code.
func (p *Pack) RevenueAccount(code string) (string, bool) {
	if p == nil {
		return "", false
	}
	return p.Payments.RevenueAccount(code)
}

// RevenueAccount returns the chart account mapped to a non-tax revenue code.
func (p PaymentsPolicy) RevenueAccount(code string) (string, bool) {
	account, ok := p.RevenueCodes[code]
	if !ok || account == "" {
		return "", false
	}
	return account, true
}

// RevenueCodeAccount is an explicit alias for RevenueAccount.
func (p *Pack) RevenueCodeAccount(code string) (string, bool) {
	return p.RevenueAccount(code)
}

// VerificationDepositMaxMinor returns the pack's largest verification deposit in minor units.
func (p *Pack) VerificationDepositMaxMinor() (int64, error) {
	if p == nil {
		return 0, fmt.Errorf("pack unavailable")
	}
	minor, err := parseMoneyMinor(p.Payments.VerificationDeposit.MaxAmount, p.FractionalDigits)
	if err != nil {
		return 0, fmt.Errorf("parse payments.verificationDeposit.maxAmount: %w", err)
	}
	if minor <= 0 {
		return 0, fmt.Errorf("parse payments.verificationDeposit.maxAmount: not positive")
	}
	return minor, nil
}
