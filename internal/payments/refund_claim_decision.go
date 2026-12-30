package payments

import (
	"slices"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/approval"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/payments/risk"
)

const (
	// RefundClaimRecommendationPath records a refund officer's recommendation.
	RefundClaimRecommendationPath = RefundClaimPath + "/recommendation"
	// RefundClaimDecisionPath records one approver decision on a recommended claim.
	RefundClaimDecisionPath = RefundClaimPath + "/decision"

	// RefundDecisionApprove counts as an approval at the current level.
	RefundDecisionApprove = "approve"
	// RefundDecisionReduce votes for a lower reservation once confirmed.
	RefundDecisionReduce = "reduce"
	// RefundDecisionReject ends the review and rejects the claim.
	RefundDecisionReject = "reject"
	// RefundDecisionReturnForInformation returns the claim to the recommender.
	RefundDecisionReturnForInformation = "return_for_information"

	refundDecisionRecommend        = "recommend"
	refundApprovalKind             = "refund"
	refundClaimPathParam           = "claim"
	refundDecisionPointer          = "/decision"
	refundRationalePointer         = "/rationale"
	refundReasonRationaleRequired  = "rationale_required"
	refundReasonDecisionUnknown    = "decision_unknown"
	refundRolesPointer             = "/roles"
	refundRolesDetail              = "A refund officer role is required."
	refundStateRecommendDetail     = "Only a reserved or pending approval claim can be recommended."
	refundStateDecisionDetail      = "The claim is not awaiting an approval decision."
	refundReviewClosedDetail       = "The approval review is not open."
	refundDecisionMakerDetail      = "The maker cannot approve their own refund claim."
	refundDecisionRoleDetail       = "The caller's role is not required by the current approval level."
	refundDecisionRationaleDetail  = "Supply a rationale for the decision."
	refundDecisionUnknownDetail    = "Choose approve, reduce, reject or return_for_information."
	refundRecommendationDetail     = "Supply a rationale for the recommendation."
	refundClaimRecommendedAction   = "refund_claim_recommended"
	refundClaimApprovedAction      = "refund_claim_approved"
	refundClaimRejectedAction      = "refund_claim_rejected"
	refundClaimReturnedAction      = "refund_claim_returned_for_information"
	refundClaimVotedAction         = "refund_claim_approval_vote"
	refundReviewAlreadyOpenDetail  = "The claim already has an open approval review."
	instructionRefundApproved      = "refund_approved"
	schemaRefundApprovedID         = "RefundApproved"
	refundDecisionChangedFieldName = "revision"
)

var refundApproverDecisions = []string{
	RefundDecisionApprove, RefundDecisionReduce, RefundDecisionReject, RefundDecisionReturnForInformation,
}

// RefundDecisionRequest carries one approver decision and its rationale.
type RefundDecisionRequest struct {
	Decision  string `json:"decision"`
	Amount    string `json:"amount,omitempty"`
	Rationale string `json:"rationale"`
}

// RefundRecommendationRequest records why a refund officer recommends a claim.
type RefundRecommendationRequest struct {
	Rationale string `json:"rationale"`
}

type refundClaimDecision struct {
	Decision string
	Actor    domain.PrincipalID
	Role     string
}

type refundDecisionRecord struct {
	ClaimReference string
	ApprovalID     int64
	Actor          domain.PrincipalID
	Role           string
	Decision       string
	Rationale      string
	DecidedAt      time.Time
	AmountMinor    int64
	InstructionID  int64
}

func refundDecisionIssue(pointer, reason, detail string) api.FieldError {
	return api.FieldError{Pointer: pointer, Reason: reason, Detail: detail}
}

func validateRefundDecisionRequest(req RefundDecisionRequest) (string, string, error) {
	decision := strings.TrimSpace(req.Decision)
	rationale := strings.TrimSpace(req.Rationale)
	var issues []api.FieldError
	if !slices.Contains(refundApproverDecisions, decision) {
		issues = append(issues, refundDecisionIssue(refundDecisionPointer,
			refundReasonDecisionUnknown, refundDecisionUnknownDetail))
	}
	if decision != RefundDecisionReduce && req.Amount != "" {
		issues = append(issues, refundDecisionIssue(refundAmountPointer, string(domain.ReasonReducedAmountInvalid), "Only a reduction accepts an amount."))
	}
	if rationale == "" {
		issues = append(issues, refundDecisionIssue(refundRationalePointer,
			refundReasonRationaleRequired, refundDecisionRationaleDetail))
	}
	return decision, rationale, newPayoutValidationError(issues...)
}

func validateRefundRecommendationRequest(req RefundRecommendationRequest) (string, error) {
	rationale := strings.TrimSpace(req.Rationale)
	if rationale == "" {
		return "", newPayoutValidationError(refundDecisionIssue(refundRationalePointer,
			refundReasonRationaleRequired, refundRecommendationDetail))
	}
	return rationale, nil
}

func refundApprovalReview(review Approval, pin pinnedApproval) approval.Review {
	return approval.Review{
		Maker:    review.Maker,
		Roles:    pinnedRoles(pin.Chain),
		Schedule: approval.Schedule{Chain: pin.Chain},
	}
}

// A fresh recommendation or a return for information starts a new vote round.
func refundApprovalVotes(decisions []refundClaimDecision) []approval.Vote {
	var votes []approval.Vote
	for _, decision := range decisions {
		switch decision.Decision {
		case refundDecisionRecommend, RefundDecisionReturnForInformation:
			votes = nil
		case RefundDecisionApprove, RefundDecisionReduce:
			votes = append(votes, approval.Vote{Signer: decision.Actor, Role: decision.Role})
		}
	}
	return votes
}

func refundApprovalProgress(review approval.Review, decisions []refundClaimDecision) (approval.Progress, error) {
	return review.Evaluate(refundApprovalVotes(decisions))
}

func refundActorVoted(decisions []refundClaimDecision, actor domain.PrincipalID) bool {
	return slices.ContainsFunc(decisions, func(decision refundClaimDecision) bool {
		return decision.Actor == actor && decision.Decision != refundDecisionRecommend
	})
}

func refundReturnState(claim RefundClaim, riskLane string) string {
	if claim.CreditReference != "" || riskLane == risk.LaneAmber || riskLane == risk.LaneRed {
		return refundVerifying
	}
	return refundReserved
}

func applyRefundApprovalProgress(claim *RefundClaim, progress approval.Progress) {
	if claim.State != refundPendingApproval || progress.Complete {
		return
	}
	claim.NextRole, claim.Remaining = progress.NextRole, progress.Remaining
}

func refundDecidedPayload(claim RefundClaim, decision, rationale string,
	progress approval.Progress,
) RefundClaimDecided {
	payload := RefundClaimDecided{
		PayloadSchema:  domain.VersionOne(SchemaRefundClaimDecided),
		ClaimReference: claim.Reference, TaxpayerReference: claim.TaxpayerReference,
		RefundReference: claim.Reference, Decision: decision, Rationale: rationale, State: claim.State,
	}
	if decision == RefundDecisionReduce {
		payload.Outcome = "reduced"
	}
	if claim.State == refundPendingApproval && !progress.Complete {
		payload.NextRole, payload.Remaining = progress.NextRole, progress.Remaining
	}
	return payload
}
