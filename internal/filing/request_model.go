package filing

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

// Shared Filing request kinds, subjects and states from roadmap section 3.6.
const (
	RequestKindExtension         = "extension"
	RequestKindExtensionOverride = "extension_override"
	RequestKindWaiver            = "waiver"
	RequestSubjectObligation     = "obligation"

	// ExtensionReasonCategoryExtension and ExtensionReasonCategoryOverride are
	// the taxpayer-facing reason categories of an extension fact. The request
	// keeps the internal free-text note separately.
	ExtensionReasonCategoryExtension = "extension"
	ExtensionReasonCategoryOverride  = "statutory_override"

	RequestStateDraft        = "draft"
	RequestStateProposed     = "proposed"
	RequestStateApproved     = "approved"
	RequestStateRejected     = "rejected"
	RequestStateSentBack     = "sent_back"
	RequestStateWithdrawn    = "withdrawn"
	RequestStateAutoRejected = "auto_rejected"
)

const (
	requestReferencePrefix    = "request-"
	requestReasonMaxLength    = 500
	requestCauseProposed      = "proposed"
	requestCauseWithdrawn     = "withdrawn"
	requestPointerReason      = "/reason"
	requestPointerRoles       = "/roles"
	requestPointerOffice      = "/office"
	requestPointerSubject     = "/obligation"
	reasonExtensionTooLate    = "extension_too_late"
	reasonTooLong             = "too_long"
	reasonFieldReasonRequired = "reason_required"
	detailReasonTooLong       = "reason must be at most 500 characters"
)

// RequestHistoryEntry is one append-only request state history row.
type RequestHistoryEntry struct {
	Sequence   int       `json:"sequence"`
	FromState  string    `json:"from_state"`
	ToState    string    `json:"to_state"`
	Cause      string    `json:"cause"`
	Actor      string    `json:"actor"`
	RecordedAt time.Time `json:"recorded_at"`
}

// RequestView is the served shape of one Filing request. Extension requests
// carry the requested length and both due dates; every kind shares the rest.
type RequestView struct {
	Issues           []AssessmentIssue     `json:"issues,omitempty"`
	Reference        string                `json:"reference"`
	Kind             string                `json:"kind"`
	SubjectKind      string                `json:"subject_kind"`
	SubjectReference string                `json:"subject_reference"`
	SubjectRevision  int                   `json:"subject_revision"`
	State            string                `json:"state"`
	ProposedBy       string                `json:"proposed_by"`
	Office           string                `json:"office"`
	Reason           string                `json:"reason"`
	RequestedDays    int                   `json:"requested_days,omitempty"`
	CurrentDueDate   string                `json:"current_due_date,omitempty"`
	ProposedDueDate  string                `json:"proposed_due_date,omitempty"`
	ReasonCategory   string                `json:"reason_category,omitempty"`
	ReturnType       string                `json:"return_type,omitempty"`
	PeriodStart      string                `json:"period_start,omitempty"`
	NewDueDate       string                `json:"new_due_date,omitempty"`
	Revision         int                   `json:"revision"`
	History          []RequestHistoryEntry `json:"history,omitempty"`

	BranchReference   string `json:"branch_reference,omitempty"`
	ResultingDocument string `json:"resulting_document,omitempty"`

	Version         int                                     `json:"version,omitempty"`
	VersionRevision int                                     `json:"version_revision,omitempty"`
	PriorVersion    int                                     `json:"prior_version,omitempty"`
	Fields          map[string]json.RawMessage              `json:"fields,omitempty"`
	Schedules       map[string][]map[string]json.RawMessage `json:"schedules,omitempty"`
	Changes         []ReturnChange                          `json:"changes,omitempty"`
	TaxDueChange    string                                  `json:"tax_due_change,omitempty"`
}

// ExtensionRequestInput is the body of POST .../extension-requests.
type ExtensionRequestInput struct {
	Reason        string `json:"reason"`
	RequestedDays *int   `json:"requested_days,omitempty"`
}

// WaiverRequestInput is the body of POST .../waiver-requests.
type WaiverRequestInput struct {
	Reason string `json:"reason"`
}

// RequestWithdrawalInput is the optional body of a request withdrawal.
type RequestWithdrawalInput struct {
	Revision *int   `json:"revision,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// ExtensionPayload is the stored payload of an extension request.
type ExtensionPayload struct {
	RequestedDays   int    `json:"requested_days"`
	CurrentDueDate  string `json:"current_due_date"`
	ProposedDueDate string `json:"proposed_due_date"`
}

// RequestIssue is one structured validation issue returned by a request
// command.
type RequestIssue struct {
	Pointer string
	Reason  string
	Detail  string
}

// RequestValidationError collects every field validation issue of a request
// so a refusal lists them all.
type RequestValidationError struct {
	Issues []RequestIssue
}

// Error implements error.
func (e *RequestValidationError) Error() string {
	return "filing request validation failed"
}

// Request is the stored request header without its history.
type Request struct {
	Reference        string
	Kind             string
	SubjectKind      string
	SubjectReference string
	SubjectRevision  int
	State            string
	ProposedBy       string
	Office           string
	Payload          []byte
	Schedule         []byte
	Reason           string
	Revision         int
	VoteRound        int
}

func newRequestReference() string {
	return requestReferencePrefix + strings.ToLower(rand.Text())
}

func validateExtensionRequest(reason string, requested *int,
	ext countrypack.FilingExtensions,
) (string, int, error) {
	trimmed, issues := validateRequiredReason(reason, "request an extension")
	days := ext.Days
	if requested != nil {
		days = *requested
		if days <= 0 || days > ext.Days {
			issues = append(issues, RequestIssue{
				Pointer: "/requested_days", Reason: "extension_days_exceed_limit",
				Detail: "requested days must be between 1 and the pack extension length",
			})
		}
	}
	if len(issues) > 0 {
		return "", 0, &RequestValidationError{Issues: issues}
	}
	return trimmed, days, nil
}

func validateWaiverRequest(reason string) (string, error) {
	trimmed, issues := validateRequiredReason(reason, "waive a filing obligation")
	if len(issues) > 0 {
		return "", &RequestValidationError{Issues: issues}
	}
	return trimmed, nil
}

func validateRequiredReason(reason, action string) (string, []RequestIssue) {
	trimmed := strings.TrimSpace(reason)
	var issues []RequestIssue
	if trimmed == "" {
		issues = append(issues, RequestIssue{
			Pointer: requestPointerReason, Reason: reasonFieldReasonRequired,
			Detail: "a reason is required to " + action,
		})
	} else if len(trimmed) > requestReasonMaxLength {
		issues = append(issues, RequestIssue{
			Pointer: requestPointerReason, Reason: reasonTooLong,
			Detail: detailReasonTooLong,
		})
	}
	return trimmed, issues
}

func validateWithdrawalRequest(in RequestWithdrawalInput) error {
	trimmed := strings.TrimSpace(in.Reason)
	if len(trimmed) > requestReasonMaxLength {
		return &RequestValidationError{Issues: []RequestIssue{{
			Pointer: requestPointerReason, Reason: reasonTooLong,
			Detail: detailReasonTooLong,
		}}}
	}
	return nil
}

func extensionTooLate(today, due string, minDaysBeforeDue int, allowAfterDue bool) (bool, error) {
	todayDay, err := parseStatutoryDay(today)
	if err != nil {
		return false, err
	}
	dueDay, err := parseStatutoryDay(due)
	if err != nil {
		return false, err
	}
	if todayDay.After(dueDay) {
		return !allowAfterDue, nil
	}
	daysBefore := int(dueDay.Sub(todayDay) / (24 * time.Hour))
	return daysBefore < minDaysBeforeDue, nil
}

func proposedExtensionDue(pack *countrypack.Pack, currentDue string, days int) (string, error) {
	due, err := parseStatutoryDay(currentDue)
	if err != nil {
		return "", err
	}
	proposed := due.AddDate(0, 0, days)
	shifted, err := pack.ShiftToBusinessDay(proposed, pack.Calendar.ShiftDirection)
	if err != nil {
		return "", fmt.Errorf("shift extension due date %s: %w", proposed.Format(time.DateOnly), err)
	}
	return shifted.Format(time.DateOnly), nil
}
