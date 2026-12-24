package filing

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/approval"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Request decision choices and history causes introduced by F2g.
const (
	RequestDecisionApprove  = "approve"
	RequestDecisionReject   = "reject"
	RequestDecisionSendBack = "send_back"

	requestCauseVoted    = "voted"
	requestCauseApproved = "approved"
	requestCauseRejected = "rejected"
	requestCauseSentBack = "sent_back"

	requestPointerDecision = "/decision"
	requestPointerRequest  = "/request"
	requestPointerDecider  = "/decider"
)

const (
	// ActionFilingExtensionDecision is the Filing event published on an
	// extension decision as the notice family's carrier.
	ActionFilingExtensionDecision = "filing_extension_decision"
	// ObligationDueDateCauseExtension identifies an extension-driven move.
	ObligationDueDateCauseExtension = "extension"
	obligationCauseExtension        = "extension"
)

// RequestDecisionInput is the body of POST .../filing-requests/{request}/decision.
type RequestDecisionInput struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason,omitempty"`
	Revision *int   `json:"revision,omitempty"`
}

// pinnedApprovalSchedule is the approval chain stored on a request when it is
// proposed, so later pack changes cannot alter an open request's route.
type pinnedApprovalSchedule struct {
	Chain []approval.Level `json:"chain"`
}

// ExtensionDecisionPayload is the typed payload of a filing_extension_decision
// Filing event.
type ExtensionDecisionPayload struct {
	Request               string `json:"request"`
	Obligation            string `json:"obligation"`
	RegistrationReference string `json:"registration_reference"`
	TaxpayerReference     string `json:"taxpayer_reference"`
	ReturnType            string `json:"return_type"`
	PeriodStart           string `json:"period_start"`
	PeriodEnd             string `json:"period_end"`
	Decision              string `json:"decision"`
	Reason                string `json:"reason,omitempty"`
	PreviousDueDate       string `json:"previous_due_date,omitempty"`
	NewDueDate            string `json:"new_due_date,omitempty"`
}

// Schema names the version 1 filing_extension_decision payload.
func (ExtensionDecisionPayload) Schema() domain.PayloadSchema {
	return domain.VersionOne("FilingExtensionDecision")
}

func pinFilingApproval(pack *countrypack.Pack, kind string) ([]byte, error) {
	if pack == nil {
		return nil, fmt.Errorf("filing pack unavailable")
	}
	review, err := pack.FilingApproval(kind)
	if err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(pinnedApprovalSchedule{Chain: review.Schedule.Chain})
	if err != nil {
		return nil, fmt.Errorf("encode approval schedule: %w", err)
	}
	return encoded, nil
}

func loadPinnedApproval(req Request, pack *countrypack.Pack) (approval.Review, error) {
	if pack == nil {
		return approval.Review{}, fmt.Errorf("filing pack unavailable")
	}
	var pinned pinnedApprovalSchedule
	if err := json.Unmarshal(req.Schedule, &pinned); err != nil {
		return approval.Review{}, fmt.Errorf("decode approval schedule for %s: %w", req.Reference, err)
	}
	if len(pinned.Chain) == 0 {
		review, err := pack.FilingApproval(req.Kind)
		if err != nil {
			return approval.Review{}, fmt.Errorf("load approval schedule for %s: %w", req.Reference, err)
		}
		return review, nil
	}
	review := approval.Review{
		Schedule: approval.Schedule{Chain: pinned.Chain},
		Roles:    pack.ApprovalRoles(),
	}
	if err := review.Schedule.Validate(review.Roles); err != nil {
		return approval.Review{}, fmt.Errorf("validate approval schedule for %s: %w", req.Reference, err)
	}
	return review, nil
}

func validateDecisionInput(in RequestDecisionInput) (string, string, error) {
	decision := strings.TrimSpace(in.Decision)
	reason := strings.TrimSpace(in.Reason)
	var issues []RequestIssue
	switch decision {
	case "":
		issues = append(issues, RequestIssue{
			Pointer: requestPointerDecision, Reason: reasonFieldRequired,
			Detail: "a decision is required",
		})
	case RequestDecisionApprove, RequestDecisionReject, RequestDecisionSendBack:
	default:
		issues = append(issues, RequestIssue{
			Pointer: requestPointerDecision, Reason: "unknown_code",
			Detail: "decision must be approve, reject or send_back",
		})
	}
	if len(reason) > requestReasonMaxLength {
		issues = append(issues, RequestIssue{
			Pointer: requestPointerReason, Reason: reasonTooLong,
			Detail: detailReasonTooLong,
		})
	}
	if decision == RequestDecisionReject && reason == "" {
		issues = append(issues, RequestIssue{
			Pointer: requestPointerReason, Reason: reasonFieldReasonRequired,
			Detail: "a reason is required to reject a request",
		})
	}
	if in.Revision != nil && *in.Revision < 1 {
		issues = append(issues, RequestIssue{
			Pointer: "/revision", Reason: "out_of_range",
			Detail: "revision must be a positive integer",
		})
	}
	if len(issues) > 0 {
		return "", "", &RequestValidationError{Issues: issues}
	}
	return decision, reason, nil
}
