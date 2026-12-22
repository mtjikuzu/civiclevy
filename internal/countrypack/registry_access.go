package countrypack

import (
	"math"
	"net/mail"
	"slices"
	"time"
)

// RegistryAccess assigns ordinary office scope and a separate reveal role per field.
type RegistryAccess struct {
	EmergencyMinutes  int64             `json:"emergencyMinutes"`
	SecurityRecipient string            `json:"securityRecipient"`
	RegionalSegments  []string          `json:"regionalSegments"`
	Unmask            map[string]string `json:"unmask"`
}

func (p *Pack) checkRegistryAccess() error {
	settings := p.RegistryAccess
	if settings.EmergencyMinutes <= 0 || settings.EmergencyMinutes > math.MaxInt64/int64(time.Minute) {
		return invalid("registryAccess.emergencyMinutes", "invalid grant lifetime")
	}
	recipient, err := mail.ParseAddress(settings.SecurityRecipient)
	if err != nil || recipient.Address != settings.SecurityRecipient {
		return invalid("registryAccess.securityRecipient", "expected a security email address")
	}
	fields := []string{"identity", ContactPhone, ContactEmail, "name", "bank_reference"}
	const setting = "registryAccess.unmask"
	if len(settings.Unmask) != len(fields) {
		return invalid(setting, "expected one role for each protected field")
	}
	for _, field := range fields {
		role := settings.Unmask[field]
		if !slices.Contains([]string{"maker", "checker", "auditor", supervisorRole}, role) || !slices.ContainsFunc(p.Roles, func(r Role) bool { return r.Code == role }) {
			return invalid(setting, "unknown staff role")
		}
	}
	allowed := []string{SizeIndividual, SizeMicro, SizeSmall, SizeMedium, SizeLarge, ServiceGroupHNWI, ServiceGroupSME, ServiceGroupInformal, ServiceGroupCustomsOnly}
	if len(settings.RegionalSegments) == 0 {
		return invalid("registryAccess.regionalSegments", "missing segments")
	}
	for i, code := range settings.RegionalSegments {
		if !slices.Contains(allowed, code) || slices.Contains(settings.RegionalSegments[:i], code) {
			return invalid("registryAccess.regionalSegments", "invalid or duplicate segment")
		}
	}
	return nil
}

// CoversAssignment intersects explicit grants with the active office. A nil
// grant inherits the office district and regional bands. An empty grant denies.
func (p *Pack) CoversAssignment(office, segment string, districts, segments []string) bool {
	district, ok := p.DistrictForOffice(office)
	if !ok || districts != nil && !slices.Contains(districts, district.Code) {
		return false
	}
	if segments == nil {
		segments = p.RegistryAccess.RegionalSegments
	}
	return len(segments) > 0 && (segment == "" || slices.Contains(segments, segment))
}
