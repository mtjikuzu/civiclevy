package payments

import (
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Refund claim information request API paths, states and event outcome.
const (
	RefundClaimInformationRequestsPath        = RefundClaimPath + "/information-requests"
	RefundClaimInformationRequestResponsePath = RefundClaimInformationRequestsPath + "/{number}/response"
	RefundInformationRequestStateOpen         = "open"
	RefundInformationRequestStateResponded    = "responded"
	RefundInformationRequestedOutcome         = "information_requested"
	refundInformationRequestPauseReason       = "information_request"
	refundInformationActionOpened             = "refund_information_request_opened"
	refundInformationActionResponded          = "refund_information_request_responded"
	refundInformationDescriptionPointer       = "/description"
	refundInformationEvidencePointer          = "/evidence_sha256"
	refundInformationStatePointer             = "/state"
	refundInformationRolePointer              = "/roles"
	refundInformationDescriptionReason        = "description_required"
	refundInformationEvidenceReason           = "evidence_required"
	refundInformationDescriptionDetail        = "Describe the evidence requested."
	refundInformationEvidenceDetail           = "Supply the SHA-256 digest of the evidence."
	refundInformationRoleDetail               = "A refund officer role is required."
	refundInformationOutstandingDetail        = "An information request is already open for this claim."
	refundInformationClaimClosedDetail        = "Only an open refund claim accepts information requests."
	refundInformationAlreadyRespondedDetail   = "This information request has already been answered."
	refundInformationEventToken               = RefundClaimDecidedAction + ":"
)

// RefundInformationRequestInput names the evidence a refund officer requests.
type RefundInformationRequestInput struct {
	Description string `json:"description"`
}

// RefundInformationRequestResponse carries the claimant's evidence digest.
type RefundInformationRequestResponse struct {
	EvidenceSHA256 string `json:"evidence_sha256"`
}

// RefundInformationRequest is one officer request for claimant evidence.
type RefundInformationRequest struct {
	ClaimReference string             `json:"claim_reference"`
	Number         int                `json:"number"`
	Description    string             `json:"description"`
	RequestedAt    time.Time          `json:"requested_at"`
	RequestedBy    domain.PrincipalID `json:"requested_by"`
	EvidenceSHA256 string             `json:"evidence_sha256,omitempty"`
	RespondedAt    *time.Time         `json:"responded_at,omitempty"`
	RespondedBy    domain.PrincipalID `json:"responded_by,omitempty"`
	State          string             `json:"state"`
}

func validateRefundInformationRequestInput(req RefundInformationRequestInput) (string, error) {
	description := strings.TrimSpace(req.Description)
	if description == "" {
		return "", newPayoutValidationError(api.FieldError{
			Pointer: refundInformationDescriptionPointer,
			Reason:  refundInformationDescriptionReason,
			Detail:  refundInformationDescriptionDetail,
		})
	}
	return description, nil
}

func validateRefundInformationResponse(req RefundInformationRequestResponse) (string, error) {
	evidence, ok := normalizeEvidenceSHA256(req.EvidenceSHA256)
	if !ok {
		return "", newPayoutValidationError(api.FieldError{
			Pointer: refundInformationEvidencePointer,
			Reason:  refundInformationEvidenceReason,
			Detail:  refundInformationEvidenceDetail,
		})
	}
	return evidence, nil
}

func refundClaimOpenForInformation(claim RefundClaim) error {
	switch claim.State {
	case refundSubmitted, refundVerifying, refundReserved:
		return nil
	default:
		return domain.NewConflict(domain.ReasonInvalidState, refundInformationStatePointer,
			refundInformationClaimClosedDetail)
	}
}

func informationOutstandingError() error {
	return domain.NewConflict(domain.ReasonInformationOutstanding, refundInformationStatePointer,
		refundInformationOutstandingDetail)
}

func refundInformationRespondedError() error {
	return domain.NewConflict(domain.ReasonInvalidState, refundInformationStatePointer,
		refundInformationAlreadyRespondedDetail)
}

// informationRequestCloseInstant bounds the pause at the pack's answer window.
func informationRequestCloseInstant(pack *countrypack.Pack, policy RefundPolicy,
	requestedAt, respondedAt time.Time,
) (time.Time, error) {
	closing, err := pauseClosingInstant(pack, requestedAt, policy.InformationRequestDays)
	if err != nil {
		return time.Time{}, domain.ErrUnavailable
	}
	if respondedAt.Before(closing) {
		return respondedAt, nil
	}
	return closing, nil
}

func refundInformationRequestView(row storedRefundInformationRequest) RefundInformationRequest {
	view := RefundInformationRequest{
		ClaimReference: row.ClaimReference, Number: row.Number, Description: row.Description,
		RequestedAt: row.RequestedAt.UTC(), RequestedBy: row.RequestedBy,
		EvidenceSHA256: row.EvidenceSHA256, RespondedBy: row.RespondedBy,
		State: RefundInformationRequestStateOpen,
	}
	if row.RespondedAt != nil {
		responded := row.RespondedAt.UTC()
		view.RespondedAt = &responded
		view.State = RefundInformationRequestStateResponded
	}
	return view
}
