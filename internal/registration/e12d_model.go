package registration

import (
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// E12d hold reason codes and lifecycle values. Legal advice is a distinct
// hold from the duplicate possible-match hold; returning a case for evidence
// uses the existing correction path and pauses the processing clock under its
// own reason.
const (
	holdOpinionRequired          = "legal_opinion_required"
	ActionLegalReferralWithdrawn = "legal_referral_withdrawn"
	LegalReferralWithdrawn       = "withdrawn"
	HoldLegalAdvice              = "legal_advice"
	holdApplicantEvidence        = "applicant_evidence"

	ActionLegalReferralOpened  = "legal_referral_opened"
	ActionLegalOpinionRecorded = "legal_opinion_recorded"

	ClarificationOpen     = "open"
	ClarificationResolved = "resolved"

	LegalReferralOpen     = "open"
	LegalReferralAnswered = "answered"

	ProcessingStateActive  = "active"
	ProcessingStatePaused  = "paused"
	ProcessingStateStopped = "stopped"
)

// Clarification is the owner-visible evidence request derived from the
// existing return history path. It is resolved when the owner resubmits a
// later revision.
type Clarification struct {
	Reference        string     `json:"reference"`
	Revision         int        `json:"revision"`
	Reason           string     `json:"reason"`
	RequestedBy      string     `json:"requested_by"`
	RequestedAt      time.Time  `json:"requested_at"`
	Status           string     `json:"status"`
	ResolvedRevision int        `json:"resolved_revision,omitempty"`
	ResolvedAt       *time.Time `json:"resolved_at,omitempty"`
}

// LegalReferral is one written statutory question routed to a legal officer.
// The opinion and evidence references are retained when answered. Optional
// view fields carry the application state, holds and processing clock when a
// referral is read from the legal queue.
type LegalReferral struct {
	AttachmentDigests   map[string]string `json:"attachment_digests,omitempty"`
	WithdrawalReason    string            `json:"withdrawal_reason,omitempty"`
	Reference           string            `json:"reference"`
	Application         string            `json:"application"`
	ApplicationRevision int               `json:"application_revision"`
	Question            string            `json:"question"`
	State               string            `json:"state"`
	ReferredBy          string            `json:"referred_by"`
	Office              string            `json:"office"`
	AnsweredBy          string            `json:"answered_by,omitempty"`
	Opinion             string            `json:"opinion,omitempty"`
	EvidenceReferences  []string          `json:"evidence_references,omitempty"`
	AnsweredAt          *time.Time        `json:"answered_at,omitempty"`
	PackVersion         string            `json:"pack_version"`
	CreatedAt           time.Time         `json:"created_at"`
	UpdatedAt           time.Time         `json:"updated_at"`
	ProcessingClock     *ProcessingClock  `json:"processing_clock,omitempty"`
	ApplicationState    string            `json:"application_state,omitempty"`
	Holds               []string          `json:"holds,omitempty"`
}

// ProcessingClock reports active processing time and time on hold separately.
// Durations are exact seconds and fractional hours calculated at read time.
type ProcessingClock struct {
	DigitalVATRemainingSeconds int64    `json:"digital_vat_remaining_seconds"`
	Application                string   `json:"application"`
	State                      string   `json:"state"`
	ActiveSeconds              int64    `json:"active_seconds"`
	OnHoldSeconds              int64    `json:"on_hold_seconds"`
	ActiveHours                float64  `json:"active_hours"`
	OnHoldHours                float64  `json:"on_hold_hours"`
	HoldReasons                []string `json:"hold_reasons"`
}

// LegalReferralRequest asks a supervisor to refer specific statutory questions
// on a submitted or held application.
type LegalReferralRequest struct {
	Revision *int    `json:"revision,omitempty"`
	Question *string `json:"question"`
}

// LegalOpinionRequest carries the legal officer's written opinion and the
// evidence references attached to it.
type LegalOpinionRequest struct {
	AttachmentDigests  map[string]string `json:"attachment_digests"`
	Revision           *int              `json:"revision,omitempty"`
	Opinion            *string           `json:"opinion"`
	EvidenceReferences []string          `json:"evidence_references"`
}

const (
	fieldLegalReferral    = "legal_referral"
	legalQuestionPointer  = "/question"
	legalOpinionPointer   = "/opinion"
	legalEvidencePointer  = "/evidence_references"
	legalQuestionMaxRunes = 1000
	legalOpinionMaxRunes  = 4000
)

func parseLegalReferralRequest(app Application, req LegalReferralRequest) (int, string, error) {
	issues := issueList{}
	revision := app.Revision
	if req.Revision != nil {
		revision = parseRevisionValue(req.Revision, &issues)
	}
	question := ""
	if req.Question == nil {
		issues.add(legalQuestionPointer, reasonMissing, "question is required")
	} else {
		trimmed := strings.TrimSpace(*req.Question)
		switch {
		case trimmed == "":
			issues.add(legalQuestionPointer, "blank", "question must not be blank")
		case utf8.RuneCountInString(*req.Question) > legalQuestionMaxRunes:
			issues.add(legalQuestionPointer, "too_long", "question must be at most 1000 characters")
		default:
			question = trimmed
		}
	}
	if len(issues) > 0 {
		return 0, "", validationError(issues)
	}
	return revision, question, nil
}

var attachmentDigest = regexp.MustCompile(`^[a-f0-9]{64}$`)

func parseLegalOpinionRequest(app Application, req LegalOpinionRequest, packEvidence func(string) bool) (string, []string, error) {
	issues := issueList{}
	if req.Revision != nil {
		revision := parseRevisionValue(req.Revision, &issues)
		if len(issues) == 0 && revision != app.Revision {
			return "", nil, ErrStaleRevision
		}
	}
	opinion := parseOpinionText(req.Opinion, &issues)
	normalized := normalizeLegalEvidence(req.EvidenceReferences, packEvidence, &issues)
	if !validDigests(normalized, req.AttachmentDigests) {
		issues.add("/attachment_digests", reasonInvalidFormat, "supply one lowercase SHA-256 digest per evidence reference")
	}
	if len(issues) > 0 {
		return "", nil, validationError(issues)
	}
	return opinion, normalized, nil
}

func parseOpinionText(value *string, issues *issueList) string {
	if value == nil {
		issues.add(legalOpinionPointer, reasonMissing, "opinion is required")
		return ""
	}
	trimmed := strings.TrimSpace(*value)
	if trimmed == "" {
		issues.add(legalOpinionPointer, "blank", "opinion must not be blank")
		return ""
	}
	if utf8.RuneCountInString(*value) > legalOpinionMaxRunes {
		issues.add(legalOpinionPointer, "too_long", "opinion must be at most 4000 characters")
		return ""
	}
	return trimmed
}

func normalizeLegalEvidence(values []string, packEvidence func(string) bool, issues *issueList) []string {
	if len(values) == 0 {
		issues.add(legalEvidencePointer, reasonMissing, "evidence is required")
		return nil
	}
	normalized := make([]string, 0, len(values))
	seen := map[string]struct{}{}
	invalid := false
	for _, raw := range values {
		value := strings.TrimSpace(raw)
		switch {
		case value == "":
			issues.add(legalEvidencePointer, "blank", "evidence references must not be blank")
		case packEvidence != nil && !packEvidence(value):
			invalid = true
		default:
			if _, exists := seen[value]; !exists {
				seen[value] = struct{}{}
				normalized = append(normalized, value)
			}
		}
	}
	if invalid {
		issues.add(legalEvidencePointer, reasonInvalidFormat, evidenceReferenceFormatDetail)
	}
	return normalized
}

// removeHold returns holds without any occurrence of reason.
func removeHold(holds []string, reason string) []string {
	out := make([]string, 0, len(holds))
	for _, hold := range holds {
		if hold == reason {
			continue
		}
		out = append(out, hold)
	}
	return dedupeStrings(out)
}

func containsHold(holds []string, reason string) bool {
	for _, hold := range holds {
		if hold == reason {
			return true
		}
	}
	return false
}

// addHold appends reason when absent.
func addHold(holds []string, reason string) []string {
	out := append([]string(nil), holds...)
	if !containsHold(out, reason) {
		out = append(out, reason)
	}
	return dedupeStrings(out)
}

// ErrLegalReferralNotFound reports an unknown legal referral reference.
var ErrLegalReferralNotFound = domain.NewError(domain.CodeNotFound, "legal referral not found")

func validDigests(refs []string, digests map[string]string) bool {
	if len(refs) != len(digests) {
		return false
	}
	for _, ref := range refs {
		if !attachmentDigest.MatchString(digests[ref]) {
			return false
		}
	}
	return true
}

func preserveLegalHolds(existing, holds []string) []string {
	for _, reason := range []string{HoldLegalAdvice, holdOpinionRequired} {
		if containsHold(existing, reason) {
			holds = addHold(holds, reason)
		}
	}
	return holds
}

func parseReferralWithdrawal(req ReasonRequest, expected int) (string, error) {
	issues := issueList{}
	revision := parseRevisionValue(req.Revision, &issues)
	reason := parseRequiredReason(req.Reason, &issues)
	if len(issues) > 0 {
		return "", validationError(issues)
	}
	if revision != expected {
		return "", ErrStaleRevision
	}
	return reason, nil
}
