package registration

import (
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/duplicate"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

// Statutory event types accepted for a verified document replacement.
const (
	StatutoryEventCitizenshipChange       = "citizenship_change"
	StatutoryEventCivilRegistryCorrection = "civil_registry_correction"
	StatutoryEventPassportRenewal         = "passport_renewal"
	StatutoryEventCorrection              = "correction"
)

// Document replacement decision states.
const (
	DocumentReplacementPending  = "pending"
	DocumentReplacementApproved = "approved"
	DocumentReplacementRejected = "rejected"
)

// Document replacement screening outcomes.
const (
	ReplacementScreeningClear   = "clear"
	ReplacementScreeningBlocked = "blocked"
)

// History and audit actions written by the replacement document workflow.
const (
	ActionReplacementRequested        = "replacement_document_requested"
	ActionReplacementValidationFailed = "replacement_document_validation_failed"
	ActionReplacementScreened         = "replacement_document_screened"
	ActionReplacementIdentityChecked  = "replacement_document_identity_checked"
	ActionReplacementApproved         = "replacement_document_approved"
	ActionReplacementRejected         = "replacement_document_rejected"
	ActionReplacementKeySwapped       = "replacement_document_key_swapped"
)

const (
	refusalTargetDocumentReplacement = "document-replacement"
	purposeDocumentReplacement       = "document_replacement"
	statutoryEventReferencePrefix    = "statute-"
	documentReplacementRefPrefix     = "repl-"
	candidatePointer                 = "/candidate"
	statutoryEventPointer            = "/statutory_event"
	statutoryEvidencePointer         = "/statutory_event/evidence_references"
)

var allowedStatutoryEventTypes = map[string]bool{
	StatutoryEventCitizenshipChange:       true,
	StatutoryEventCivilRegistryCorrection: true,
	StatutoryEventPassportRenewal:         true,
	StatutoryEventCorrection:              true,
}

// DocumentKey is a normalized verified identity document key.
type DocumentKey struct {
	Kind           string `json:"kind"`
	Issuer         string `json:"issuer"`
	DocumentKind   string `json:"document_kind"`
	Number         string `json:"number"`
	DocumentExpiry string `json:"document_expiry,omitempty"`
}

// StatutoryEvent is a persisted authenticated statutory event linked to one
// individual and carrying the evidence that supports a document replacement.
type StatutoryEvent struct {
	Reference          string    `json:"reference"`
	Party              string    `json:"party"`
	Type               string    `json:"type"`
	Reason             string    `json:"reason,omitempty"`
	EventDate          string    `json:"event_date,omitempty"`
	EvidenceReferences []string  `json:"evidence_references"`
	AuthenticatedBy    string    `json:"authenticated_by"`
	RecordedAt         time.Time `json:"recorded_at"`
}

// StatutoryEventProposal is the request payload for a statutory event.
type StatutoryEventProposal struct {
	Type               *string  `json:"type"`
	EvidenceReferences []string `json:"evidence_references"`
	EventDate          *string  `json:"event_date,omitempty"`
	Reason             *string  `json:"reason,omitempty"`
}

// DocumentScreening records the latest duplicate screening outcome.
type DocumentScreening struct {
	Outcome    string `json:"outcome"`
	Candidates int    `json:"candidates"`
}

// DocumentIdentityCheck records the latest identity verification outcome.
type DocumentIdentityCheck struct {
	Outcome        string `json:"outcome"`
	Reason         string `json:"reason,omitempty"`
	BasisReference string `json:"basis_reference,omitempty"`
}

// DocumentReplacementRequest is one persisted replacement document request.
type DocumentReplacementRequest struct {
	Reference           string                `json:"reference"`
	Party               string                `json:"party"`
	Taxpayer            string                `json:"taxpayer"`
	TIN                 string                `json:"tin"`
	StatutoryEvent      StatutoryEvent        `json:"statutory_event"`
	PreviousIdentity    string                `json:"previous_identity"`
	PreviousDocument    DocumentKey           `json:"previous_document"`
	CandidateDocument   DocumentKey           `json:"candidate_document"`
	OfficialName        string                `json:"official_name,omitempty"`
	BirthDate           string                `json:"birth_date,omitempty"`
	Locality            string                `json:"locality,omitempty"`
	Revision            int                   `json:"revision"`
	TargetPartyRevision int                   `json:"target_party_revision"`
	Reason              string                `json:"reason,omitempty"`
	Requester           string                `json:"requester"`
	Office              string                `json:"office"`
	DecisionState       string                `json:"decision_state"`
	DecidedBy           string                `json:"decided_by,omitempty"`
	DecidedAt           *time.Time            `json:"decided_at,omitempty"`
	DecisionReason      string                `json:"decision_reason,omitempty"`
	Screening           DocumentScreening     `json:"screening"`
	IdentityCheck       DocumentIdentityCheck `json:"identity_check"`
	SwappedIdentity     string                `json:"swapped_identity,omitempty"`
	ArchivedIdentity    string                `json:"archived_identity,omitempty"`
	CreatedAt           time.Time             `json:"created_at"`
	UpdatedAt           time.Time             `json:"updated_at"`
}

// DocumentReplacementProposalRequest is an officer request to replace a
// verified document key through an authenticated statutory event.
type DocumentReplacementProposalRequest struct {
	Revision       *int                    `json:"revision,omitempty"`
	StatutoryEvent *StatutoryEventProposal `json:"statutory_event"`
	Candidate      *party.Identity         `json:"candidate"`
	Reason         *string                 `json:"reason,omitempty"`
}

// DocumentReplacementDecisionRequest carries an independent checker decision.
type DocumentReplacementDecisionRequest struct {
	Revision *int    `json:"revision,omitempty"`
	Reason   *string `json:"reason"`
}

type parsedStatutoryEvent struct {
	Type               string
	Reason             string
	EventDate          string
	EvidenceReferences []string
}

type parsedDocumentReplacement struct {
	Event    parsedStatutoryEvent
	Reason   string
	Profile  party.Profile
	Key      duplicate.Key
	Expiry   string
	Identity party.Identity
}

func isAllowedStatutoryEventType(value string) bool {
	return allowedStatutoryEventTypes[value]
}

func validEvidenceReference(value string, pack *countrypack.Pack) bool {
	spec := pack.Identity.EvidenceToken
	if len(value) < spec.MinLength || len(value) > spec.MaxLength {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}

func parseOptionalEventReason(value *string, issues *issueList) string {
	if value == nil {
		return ""
	}
	if utf8.RuneCountInString(*value) > 500 {
		issues.add("/statutory_event/reason", "too_long", "reason must be at most 500 characters")
		return ""
	}
	return *value
}

func parseStatutoryEventType(input *string, issues *issueList) string {
	if input == nil || strings.TrimSpace(*input) == "" {
		issues.add(statutoryEventPointer+"/type", reasonMissing, "statutory event type is required")
		return ""
	}
	value := strings.ToLower(strings.TrimSpace(*input))
	if !isAllowedStatutoryEventType(value) {
		issues.add(statutoryEventPointer+"/type", reasonUnknownCode, "must be a supported statutory event type")
	}
	return value
}

func parseStatutoryEventDate(input *string, today string, issues *issueList) string {
	if input == nil {
		return ""
	}
	value := strings.TrimSpace(*input)
	switch {
	case value == "":
		return ""
	case !validDay(value):
		issues.add(statutoryEventPointer+"/event_date", reasonInvalidFormat, detailInvalidDate)
	case value > today:
		issues.add(statutoryEventPointer+"/event_date", "future_date", "event date cannot be in the future")
	}
	return value
}

func parseEvidenceReferences(input []string, pack *countrypack.Pack, issues *issueList) []string {
	set := map[string]struct{}{}
	blank := false
	invalid := false
	for _, raw := range input {
		value := strings.TrimSpace(raw)
		if value == "" {
			blank = true
			continue
		}
		if !validEvidenceReference(value, pack) {
			invalid = true
			continue
		}
		set[value] = struct{}{}
	}
	out := make([]string, 0, len(set))
	for value := range set {
		out = append(out, value)
	}
	sort.Strings(out)
	switch {
	case len(out) == 0 && invalid:
		issues.add(statutoryEvidencePointer, reasonInvalidFormat, "evidence references must be 8 to 32 letters or digits")
	case len(out) == 0 && blank:
		issues.add(statutoryEvidencePointer, "blank", "evidence references must not be blank")
	case len(out) == 0:
		issues.add(statutoryEvidencePointer, reasonMissing, "statutory event evidence is required")
	case invalid || blank:
		issues.add(statutoryEvidencePointer, reasonInvalidFormat, "evidence references must be 8 to 32 letters or digits")
	}
	return out
}

func parseStatutoryEventProposal(input *StatutoryEventProposal, pack *countrypack.Pack,
	today string, issues *issueList) parsedStatutoryEvent {
	if input == nil {
		issues.add(statutoryEventPointer, reasonMissing, "an authenticated statutory event is required")
		return parsedStatutoryEvent{}
	}
	return parsedStatutoryEvent{
		Type:               parseStatutoryEventType(input.Type, issues),
		Reason:             parseOptionalEventReason(input.Reason, issues),
		EventDate:          parseStatutoryEventDate(input.EventDate, today, issues),
		EvidenceReferences: parseEvidenceReferences(input.EvidenceReferences, pack, issues),
	}
}

func parseReplacementReason(value *string, issues *issueList) string {
	if value == nil {
		return ""
	}
	if utf8.RuneCountInString(*value) > 500 {
		issues.add("/reason", "too_long", "reason must be at most 500 characters")
		return ""
	}
	return *value
}

func parseCandidateReplacementDocument(input *party.Identity, base party.Profile,
	pack *countrypack.Pack, today string, issues *issueList) (party.Profile, duplicate.Key, string) {
	if input == nil {
		issues.add(candidatePointer, reasonMissing, "candidate document is required")
		return party.Profile{}, duplicate.Key{}, ""
	}
	candidate := *input
	candidateProfile := base
	candidateProfile.Identity = &candidate
	documentIssues := party.ValidateProfile(duplicate.KindIndividual, purposeFull, &candidateProfile,
		pack, today)
	*issues = append(*issues, documentIssues...)
	if len(documentIssues) > 0 {
		return party.Profile{}, duplicate.Key{}, ""
	}
	subject, err := subjectFromProfile(duplicate.KindIndividual, candidateProfile)
	if err != nil {
		issues.add(candidatePointer, reasonInvalidValue, "candidate document must be complete")
		return party.Profile{}, duplicate.Key{}, ""
	}
	key, complete, keyErr := duplicate.NormalizeKey(subject, pack)
	if keyErr != nil || !complete {
		issues.add(candidatePointer, reasonInvalidValue, "candidate document key is invalid")
		return party.Profile{}, duplicate.Key{}, ""
	}
	expiry := ""
	if candidateProfile.Identity.DocumentExpiry != nil {
		expiry = strings.TrimSpace(*candidateProfile.Identity.DocumentExpiry)
	}
	return candidateProfile, key, expiry
}

func validReplacementProposal(input DocumentReplacementProposalRequest, pack *countrypack.Pack,
	today string, base party.Profile) (parsedDocumentReplacement, error) {
	issues := issueList{}
	out := parsedDocumentReplacement{}
	out.Event = parseStatutoryEventProposal(input.StatutoryEvent, pack, today, &issues)
	out.Reason = parseReplacementReason(input.Reason, &issues)
	profile, key, expiry := parseCandidateReplacementDocument(input.Candidate, base, pack, today, &issues)
	if len(issues) > 0 {
		return parsedDocumentReplacement{}, validationError(issues)
	}
	out.Key = key
	out.Expiry = expiry
	out.Identity = party.Identity{
		DocumentKind:   replacementStringPtr(key.DocumentKind),
		IssuingCountry: replacementStringPtr(key.Issuer),
		DocumentNumber: replacementStringPtr(key.Number),
	}
	if expiry != "" {
		out.Identity.DocumentExpiry = replacementStringPtr(expiry)
	}
	out.Profile = profile
	out.Profile.Identity = &out.Identity
	return out, nil
}

func replacementStringPtr(value string) *string {
	return &value
}

func documentKeyFromDuplicate(key duplicate.Key, expiry string) DocumentKey {
	return DocumentKey{
		Kind:           key.Kind,
		Issuer:         key.Issuer,
		DocumentKind:   key.DocumentKind,
		Number:         key.Number,
		DocumentExpiry: expiry,
	}
}
