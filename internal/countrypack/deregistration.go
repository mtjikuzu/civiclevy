package countrypack

import "strings"

// DeregistrationBalanceTolerance returns the configured small-balance write-off
// tolerance text for deregistration clearance. An unset tolerance means zero.
func (p *Pack) DeregistrationBalanceTolerance() string {
	if p != nil {
		if tolerance := strings.TrimSpace(p.Deregistration.BalanceTolerance); tolerance != "" {
			return tolerance
		}
	}
	return "0"
}

// MoneyMinor parses a nonnegative money value using the pack's fractional
// digits. A nil pack falls back to two fractional digits.
func (p *Pack) MoneyMinor(amount string) (int64, error) {
	digits := 2
	if p != nil {
		digits = p.FractionalDigits
	}
	return parseMoneyMinor(strings.TrimSpace(amount), digits)
}
