package countrypack

import "time"

// CredentialValidity counts the UTC issue date as the first valid day.
type CredentialValidity struct {
	Days         int   `json:"days"`
	ReminderDays []int `json:"reminderDays"`
}

// Notice actions also identify the templates required by enabled reminders.
const (
	CertificateExpiry = "credential_expiry"
	IdentityExpiry    = "identity_expiry"
)

func (p *Pack) checkCredentialValidity() error {
	for kind, rule := range p.Credential.Validity {
		switch kind {
		case "registration", "tax_type", "deregistration_notice", "deregistration_certificate":
		default:
			return invalid("credential.validity", "unknown credential family")
		}
		if !p.validCalendarSpan(rule.Days) {
			return invalid("credential.validity", "invalid validity period")
		}
		if err := p.checkReminderDays(CertificateExpiry, rule.ReminderDays, rule.Days); err != nil {
			return err
		}
	}
	return p.checkReminderDays(IdentityExpiry, p.Credential.IdentityReminderDays, 0)
}

func (p *Pack) checkReminderDays(action string, offsets []int, period int) error {
	if len(offsets) > 0 && len(p.Notices[action].Templates) == 0 {
		return invalid(action, "missing reminder templates")
	}
	seen := make(map[int]bool)
	for _, days := range offsets {
		if !p.validCalendarSpan(days) || seen[days] || (period > 0 && days >= period) {
			return invalid(action, "invalid or duplicate reminder offset")
		}
		seen[days] = true
	}
	return nil
}

// Keep dates representable as four-digit RFC 3339 years throughout the pack.
func (p *Pack) validCalendarSpan(days int) bool {
	last, err := parsePackDate(p.ValidUntil)
	if err != nil || days <= 0 {
		return false
	}
	limit := time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
	return int64(days) <= (limit.Unix()-last.Unix())/int64(24*time.Hour/time.Second)
}
