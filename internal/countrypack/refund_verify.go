package countrypack

import "fmt"

// FilingRefunds holds the pack's filing refund settings.
type FilingRefunds struct {
	// VerifyAbove is the credit above which a handoff carries the refund
	// verification hold.
	VerifyAbove string `json:"verifyAbove"`
}

func (p *Pack) checkRefunds() error {
	if _, err := parseMoneyMinor(p.Filing.Refunds.VerifyAbove, p.FractionalDigits); err != nil {
		return invalid("filing.refunds.verifyAbove", reasonInvalidThreshold)
	}
	return nil
}

// RefundVerifyAboveMinor returns the pack's refund verification threshold in
// minor units.
func (p *Pack) RefundVerifyAboveMinor() (int64, error) {
	if p == nil {
		return 0, fmt.Errorf("pack unavailable")
	}
	minor, err := parseMoneyMinor(p.Filing.Refunds.VerifyAbove, p.FractionalDigits)
	if err != nil {
		return 0, fmt.Errorf("parse filing.refunds.verifyAbove: %w", err)
	}
	return minor, nil
}

// FlagsRefundClaim reports whether an assessed amount is a credit above the
// pack's refund verification threshold.
func (p *Pack) FlagsRefundClaim(assessedMinor int64) (bool, error) {
	threshold, err := p.RefundVerifyAboveMinor()
	if err != nil {
		return false, err
	}
	return assessedMinor < 0 && -assessedMinor > threshold, nil
}
