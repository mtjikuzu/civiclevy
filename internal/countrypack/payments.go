package countrypack

import "fmt"

// PaymentsPolicy is the Payments section of a country pack. Feature settings
// are added by the items that own them.
type PaymentsPolicy struct {
	VerificationDeposit VerificationDepositPolicy `json:"verificationDeposit"`
}

// VerificationDepositPolicy bounds the small deposits paid to verify a payout account.
type VerificationDepositPolicy struct {
	MaxAmount string `json:"maxAmount"`
}

func (p *Pack) checkPayments() error {
	if _, err := p.VerificationDepositMaxMinor(); err != nil {
		return invalid("payments.verificationDeposit.maxAmount", reasonInvalidThreshold)
	}
	return nil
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
