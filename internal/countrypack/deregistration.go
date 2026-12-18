package countrypack

import "strings"

// DefaultDeregistrationRetentionYears is the statutory fallback retention
// period for a terminal taxpayer record.
const DefaultDeregistrationRetentionYears = 10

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

// DeregistrationRetentionYears returns the configured read-only archive
// retention period in years. An unset period falls back to the reference
// statutory default of 10 years.
func (p *Pack) DeregistrationRetentionYears() int {
	if p != nil && p.Deregistration.RetentionYears > 0 {
		return p.Deregistration.RetentionYears
	}
	return DefaultDeregistrationRetentionYears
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
