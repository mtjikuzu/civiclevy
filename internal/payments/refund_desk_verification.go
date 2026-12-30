package payments

import (
	"slices"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/payments/risk"
)

// Refund desk verification routes, recommendations, lane override states and
// audit identifiers.
const (
	// RefundClaimVerificationOutcomePath records a refund officer's desk
	// verification outcome with its evidence.
	RefundClaimVerificationOutcomePath = RefundClaimPath + "/verification-outcome"
	// RefundClaimLaneOverridePath proposes or confirms a lower risk lane.
	RefundClaimLaneOverridePath = RefundClaimPath + "/lane-override"

	// RefundRecommendationApprove recommends approving the claim amount.
	RefundRecommendationApprove = "approve"
	// RefundRecommendationReduce recommends reducing the claim amount.
	RefundRecommendationReduce = "reduce"
	// RefundRecommendationReject recommends rejecting the claim.
	RefundRecommendationReject = "reject"

	// RefundLaneOverridePending marks a lane override awaiting a second officer.
	RefundLaneOverridePending = "pending"
	// RefundLaneOverrideConfirmed marks a lane override agreed by two officers.
	RefundLaneOverrideConfirmed = "confirmed"

	refundVerificationRecommendationPointer = "/recommendation"
	refundVerificationEvidencePointer       = "/evidence_sha256"
	refundLanePointer                       = "/lane"
	refundLaneMakerPointer                  = "/maker"
	refundReasonVerificationEvidence        = "evidence_required"
	refundReasonRecommendationUnknown       = "recommendation_unknown"
	refundReasonLaneInvalid                 = "lane_invalid"
	refundVerificationStateDetail           = "Only a risk-routed verifying claim can record a verification outcome."
	refundVerificationEvidenceDetail        = "Supply the SHA-256 digest of the verification evidence."
	refundRecommendationUnknownDetail       = "Choose approve, reduce or reject."
	refundLaneStateDetail                   = "Only a verifying claim can override its risk lane."
	refundLaneInvalidDetail                 = "Choose green, amber or red."
	refundLanePendingDetail                 = "Another lane override is pending for this claim."
	refundLaneNotLowerDetail                = "Choose a lane lower than the current risk lane."
	refundLaneRationaleDetail               = "Supply a rationale for the lane override."
	refundLaneMakerDetail                   = "A second refund officer must agree to the lane override."
	refundLaneOverrideField                 = "lane_override"
	refundVerificationLaneField             = "verification_lane"
	refundVerificationRecommendationField   = "verification_recommendation"
	refundVerificationEvidenceField         = "evidence_sha256"
	refundVerificationOutcomeAction         = "refund_claim_verification_outcome"
	refundLaneOverrideRequestedAction       = "refund_claim_lane_override_requested"
	refundLaneOverrideConfirmedAction       = "refund_claim_lane_override_confirmed"
	refundVerificationOutcomePurpose        = "refund_claim_verification_outcome"
	refundLaneOverridePurpose               = "refund_claim_lane_override"
)

// RefundVerificationOutcomeRequest records the outcome of desk verification.
type RefundVerificationOutcomeRequest struct {
	Recommendation string `json:"recommendation"`
	EvidenceSHA256 string `json:"evidence_sha256"`
	Rationale      string `json:"rationale,omitempty"`
}

// RefundLaneOverrideRequest asks a second officer to lower a claim's risk lane.
type RefundLaneOverrideRequest struct {
	Lane      string `json:"lane"`
	Rationale string `json:"rationale"`
}

// RefundLaneOverride shows a proposed or confirmed lower risk lane.
type RefundLaneOverride struct {
	ClaimReference string             `json:"claim_reference"`
	FromLane       string             `json:"from_lane"`
	ToLane         string             `json:"to_lane"`
	Score          int                `json:"score"`
	Rationale      string             `json:"rationale"`
	RequestedBy    domain.PrincipalID `json:"requested_by"`
	ConfirmedBy    domain.PrincipalID `json:"confirmed_by,omitempty"`
	State          string             `json:"state"`
	RequestedAt    time.Time          `json:"requested_at"`
	ConfirmedAt    *time.Time         `json:"confirmed_at,omitempty"`
}

type refundVerificationOutcome struct {
	recommendation string
	evidenceSHA256 string
	rationale      string
}

func validateRefundVerificationOutcome(req RefundVerificationOutcomeRequest) (refundVerificationOutcome, error) {
	var issues []api.FieldError
	recommendation := strings.TrimSpace(req.Recommendation)
	if !slices.Contains([]string{RefundRecommendationApprove, RefundRecommendationReduce, RefundRecommendationReject}, recommendation) {
		issues = append(issues, refundDecisionIssue(refundVerificationRecommendationPointer,
			refundReasonRecommendationUnknown, refundRecommendationUnknownDetail))
	}
	evidence, ok := normalizeSHA256(req.EvidenceSHA256)
	if !ok {
		issues = append(issues, refundDecisionIssue(refundVerificationEvidencePointer,
			refundReasonVerificationEvidence, refundVerificationEvidenceDetail))
	}
	if len(issues) > 0 {
		return refundVerificationOutcome{}, newPayoutValidationError(issues...)
	}
	return refundVerificationOutcome{
		recommendation: recommendation, evidenceSHA256: evidence,
		rationale: strings.TrimSpace(req.Rationale),
	}, nil
}

func validateRefundLaneOverride(req RefundLaneOverrideRequest) (string, string, error) {
	var issues []api.FieldError
	lane := strings.ToLower(strings.TrimSpace(req.Lane))
	if refundLaneRank(lane) < 0 {
		issues = append(issues, refundDecisionIssue(refundLanePointer,
			refundReasonLaneInvalid, refundLaneInvalidDetail))
	}
	rationale := strings.TrimSpace(req.Rationale)
	if rationale == "" {
		issues = append(issues, refundDecisionIssue(refundRationalePointer,
			refundReasonRationaleRequired, refundLaneRationaleDetail))
	}
	if len(issues) > 0 {
		return "", "", newPayoutValidationError(issues...)
	}
	return lane, rationale, nil
}

func refundLaneRank(lane string) int {
	switch lane {
	case risk.LaneGreen:
		return 0
	case risk.LaneAmber:
		return 1
	case risk.LaneRed:
		return 2
	default:
		return -1
	}
}

func refundLaneLower(current, target string) bool {
	currentRank, targetRank := refundLaneRank(current), refundLaneRank(target)
	return currentRank >= 0 && targetRank >= 0 && targetRank < currentRank
}

func checkRefundVerificationState(claim RefundClaim, score RefundRiskScore) error {
	if claim.State != refundVerifying ||
		(score.Lane != risk.LaneAmber && score.Lane != risk.LaneRed) {
		return domain.NewConflict(domain.ReasonInvalidState, refundStatePointer, refundVerificationStateDetail)
	}
	return nil
}

func checkRefundLaneState(claim RefundClaim) error {
	if claim.State != refundVerifying {
		return domain.NewConflict(domain.ReasonInvalidState, refundStatePointer, refundLaneStateDetail)
	}
	return nil
}
