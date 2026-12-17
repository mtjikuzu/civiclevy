package registration

import "encoding/json"

// Trader enquiry recipients and semantic field keys.
const (
	EnquiryRecipientCustoms           = "customs"
	EnquiryRecipientSingleWindow      = "single_window"
	EnquiryRecipientSingleWindowAlias = "single-window"

	enquiryPurpose        = "trader enquiry"
	enquiryIdentifierTIN  = "tin"
	enquiryIdentifierPass = "pass"
	enquiryEligibleValue  = "eligible"
	enquiryReviewValue    = "review_required"
	enquiryStandardValue  = "standard"
	enquiryRoleNone       = "none"
	enquiryImportRole     = "importer"
	enquiryExportRole     = "exporter"
)

// Trader enquiry outcomes.
const (
	EnquiryOutcomeEligible       = "eligible"
	EnquiryOutcomeRestricted     = "restricted"
	EnquiryOutcomeReviewRequired = "review_required"
	EnquiryOutcomeNotFound       = "not_found"
)

// Trader enquiry restriction reasons. These are deterministic codes returned
// with a restricted outcome before any personal field is released.
const (
	EnquiryReasonExpiredPass              = "expired_pass"
	EnquiryReasonPassRevoked              = "pass_revoked"
	EnquiryReasonPassConverted            = "pass_converted"
	EnquiryReasonPassNotStarted           = "pass_not_started"
	EnquiryReasonPassUnusable             = "pass_unusable"
	EnquiryReasonSuspendedParent          = "suspended_parent"
	EnquiryReasonDormantParent            = "parent_dormant"
	EnquiryReasonInactiveParent           = "parent_inactive"
	EnquiryReasonMissingCustomsMembership = "missing_customs_membership"
)

// TraderEnquiry is the recipient-shaped answer to a trader enquiry. Fields
// contains only the crosswalk exchange names granted to the recipient; an
// ungranted field is absent rather than empty or placeholder. Recipient,
// Outcome and Reason are response-envelope metadata, not granted fields.
type TraderEnquiry struct {
	Recipient string            `json:"recipient,omitempty"`
	Outcome   string            `json:"outcome"`
	Reason    string            `json:"reason,omitempty"`
	Fields    map[string]string `json:"fields,omitempty"`
}

const (
	enquiryMetaRecipient = "recipient"
	enquiryMetaOutcome   = "outcome"
	enquiryMetaReason    = "reason"
)

// MarshalJSON writes the crosswalk fields at the top level alongside the
// envelope metadata. encoding/json sorts map keys, so repeated calls produce
// identical bytes.
func (e TraderEnquiry) MarshalJSON() ([]byte, error) {
	out := make(map[string]any, len(e.Fields)+3)
	for key, value := range e.Fields {
		out[key] = value
	}
	if e.Recipient != "" {
		out[enquiryMetaRecipient] = e.Recipient
	}
	if e.Outcome != "" {
		out[enquiryMetaOutcome] = e.Outcome
	}
	if e.Reason != "" {
		out[enquiryMetaReason] = e.Reason
	}
	return json.Marshal(out)
}

// UnmarshalJSON accepts the flat representation produced by MarshalJSON.
func (e *TraderEnquiry) UnmarshalJSON(data []byte) error {
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	e.Recipient = ""
	e.Outcome = ""
	e.Reason = ""
	e.Fields = make(map[string]string)
	for key, value := range raw {
		text, ok := value.(string)
		if !ok {
			continue
		}
		switch key {
		case enquiryMetaRecipient:
			e.Recipient = text
		case enquiryMetaOutcome:
			e.Outcome = text
		case enquiryMetaReason:
			e.Reason = text
		default:
			e.Fields[key] = text
		}
	}
	return nil
}
