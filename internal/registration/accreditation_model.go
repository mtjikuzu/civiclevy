package registration

import (
	"time"

	"github.com/mtjikuzu/civiclevy/internal/party"
)

const (
	// ActionAccreditationApproved records the initial approval of an
	// accreditation exemption.
	ActionAccreditationApproved = "accreditation_status_approved"

	// ActionAccreditationSuspension records automatic suspension of an expired
	// accreditation exemption.
	ActionAccreditationSuspension = "accreditation_exemption_suspended"

	// AccreditationDestinationCaseOfficer routes the expiry review task to a
	// case officer, matching the suspension expiry review destination.
	AccreditationDestinationCaseOfficer = "case_officer"
	// AccreditationTaskActionExpiryReview names the officer review task raised
	// when an accreditation exemption expires without renewal.
	AccreditationTaskActionExpiryReview = "accreditation_expiry_review"

	// FilingSignalActive is the ordinary, unsuppressed filing signal.
	FilingSignalActive = "active"
	// FilingSignalSuppressed is the filing signal of an exempt tax type.
	FilingSignalSuppressed = "suppressed"

	purposeAccreditation      = "accreditation_exemption"
	accreditationStateActive  = "active"
	accreditationStateSuspend = "suspended"
	accreditationReason       = "accreditation_expiry_reached"
)

// FilingSignal is the effective filing signal for one party and tax type.
type FilingSignal struct {
	Party     string    `json:"party"`
	TaxType   string    `json:"tax_type"`
	State     string    `json:"state"`
	Exemption string    `json:"exemption,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

// accreditationTaxType returns the first tax type the pack exempts for the
// subtype, or the empty string when the subtype is not a pack accreditation.
func (s *Service) accreditationTaxType(subtype string) string {
	policy, found := s.pack.FindAccreditation(subtype)
	if !found || len(policy.ExemptTaxTypes) == 0 {
		return ""
	}
	return policy.ExemptTaxTypes[0]
}

type accreditationRecord struct {
	Reference       string
	Party           string
	Taxpayer        string
	Subtype         string
	AccreditationNo string
	ExemptionScope  string
	ValidStart      string
	ValidEnd        string
	State           string
	PartyRevision   int
	SuspendedAt     *time.Time
}

// profileAccreditation returns the accreditation fields of a profile snapshot.
func profileAccreditation(p party.Profile) (number, validFrom, validUntil, scope string) {
	if p.AccreditationNumber != nil {
		number = *p.AccreditationNumber
	}
	if p.AccreditationValidFrom != nil {
		validFrom = *p.AccreditationValidFrom
	}
	if p.AccreditationValidUntil != nil {
		validUntil = *p.AccreditationValidUntil
	}
	if p.ExemptionScope != nil {
		scope = *p.ExemptionScope
	}
	return number, validFrom, validUntil, scope
}
