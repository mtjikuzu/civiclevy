package payments

import (
	"fmt"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	// RefundFundingsPath records and lists the refund funding gate.
	RefundFundingsPath = "/api/v1/refund-fundings"
	// RefundClaimStateQueued marks a funded claim in the payout queue.
	RefundClaimStateQueued = "queued"
	// RefundClaimStatePaid marks a claim whose payout the ledger settled.
	RefundClaimStatePaid = "paid"
	// RefundClaimStateReturned marks a claim whose payout returned to credit.
	RefundClaimStateReturned = "returned"

	refundFundingTargetKind  = "refund_funding"
	refundFundingPurpose     = "refund_funding"
	refundFundingRecorded    = "refund_funding_recorded"
	refundClaimQueuedAction  = "refund_claim_queued"
	refundFundingClaimsField = "claims"
	refundFundingTotalField  = "total"
	refundFundingRevision    = "revision"

	refundFundingClaimsPointer = "/claims"
	refundFundingTotalPointer  = "/total"
	refundFundingRolesPointer  = "/roles"

	refundFundingClaimRequired  = "claim_required"
	refundFundingClaimsRequired = "claims_required"
	refundFundingClaimDuplicate = "claim_duplicated"
	refundFundingInvalidAmount  = "invalid_amount"
	refundFundingTotalMismatch  = "total_mismatch"

	refundFundingClaimsRequiredDetail = "Supply at least one claim reference."
	refundFundingClaimRequiredDetail  = "Supply a claim reference."
	refundFundingClaimDuplicateDetail = "List each claim once."
	refundFundingClaimNotQueuedDetail = "The claim is not awaiting funding."
	refundFundingAmountDetail         = "Supply a positive amount in the account currency."
	refundFundingTotalMismatchDetail  = "The total must equal the sum of the claims' net residuals."
	refundFundingApproverDetail       = "A funding officer must not be the maker or an approver of a funded claim."

	refundFundingAccessDescription = "A treasury officer with release_payout records that funds are available for awaiting-funding claims and lists recorded fundings."
)

// RefundFundingRequest lists the claims awaiting funding and an optional total.
type RefundFundingRequest struct {
	Claims []string `json:"claims"`
	Total  string   `json:"total,omitempty"`
}

// RefundFunding is a recorded decision that funds are available for the
// listed claims. Total is rendered at the pack's currency scale.
type RefundFunding struct {
	Reference  string    `json:"reference"`
	Total      string    `json:"total"`
	Currency   string    `json:"currency"`
	Claims     []string  `json:"claims"`
	RecordedBy string    `json:"recorded_by"`
	RecordedAt time.Time `json:"recorded_at"`
}

type refundFundingInput struct {
	claims         []string
	totalMinor     int64
	totalSpecified bool
}

type storedRefundFunding struct {
	Reference        string
	TotalMinor       int64
	Currency         string
	FractionalDigits int
	RecordedBy       string
	RecordedAt       time.Time
	Claims           []string
}

func refundFundingIssue(pointer, reason, detail string) api.FieldError {
	return api.FieldError{Pointer: pointer, Reason: reason, Detail: detail}
}

func parseRefundFundingRequest(pack *countrypack.Pack, req RefundFundingRequest) (refundFundingInput, error) {
	claims, issues := normalizeClaimReferences(req.Claims)
	input := refundFundingInput{claims: claims}
	if total := strings.TrimSpace(req.Total); total != "" {
		money, err := pack.Money(total)
		if err != nil || money.MinorUnits() <= 0 {
			issues = append(issues, refundFundingIssue(refundFundingTotalPointer,
				refundFundingInvalidAmount, refundFundingAmountDetail))
		} else {
			input.totalMinor, input.totalSpecified = money.MinorUnits(), true
		}
	}
	if len(issues) > 0 {
		return refundFundingInput{}, newFieldValidationError(issues...)
	}
	return input, nil
}

func normalizeClaimReferences(raw []string) ([]string, []api.FieldError) {
	if len(raw) == 0 {
		return nil, []api.FieldError{refundFundingIssue(refundFundingClaimsPointer,
			refundFundingClaimsRequired, refundFundingClaimsRequiredDetail)}
	}
	claims := make([]string, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	var issues []api.FieldError
	for i, value := range raw {
		ref := strings.TrimSpace(value)
		pointer := fmt.Sprintf("%s/%d", refundFundingClaimsPointer, i)
		switch {
		case ref == "":
			issues = append(issues, refundFundingIssue(pointer,
				refundFundingClaimRequired, refundFundingClaimRequiredDetail))
		case seen[ref]:
			issues = append(issues, refundFundingIssue(pointer,
				refundFundingClaimDuplicate, refundFundingClaimDuplicateDetail))
		default:
			seen[ref] = true
			claims = append(claims, ref)
		}
	}
	return claims, issues
}

func refundFundingClaimReady(claim RefundClaim) bool {
	return claim.Reference != "" && claim.State == RefundClaimStateAwaitingFunding && claim.residualMinor != nil
}

func refundFundingTotal(pack *countrypack.Pack, claims []RefundClaim) (int64, error) {
	if pack == nil || len(claims) == 0 {
		return 0, domain.ErrUnavailable
	}
	total := int64(0)
	for _, claim := range claims {
		if claim.Currency != pack.Currency || claim.fractionalDigits != pack.FractionalDigits ||
			claim.residualMinor == nil || *claim.residualMinor <= 0 {
			return 0, domain.ErrUnavailable
		}
		total += *claim.residualMinor
	}
	return total, nil
}

func refundFundingStoredView(row storedRefundFunding) (RefundFunding, error) {
	money, err := domain.NewMoney(row.Currency, row.FractionalDigits, row.TotalMinor)
	if err != nil || len(row.Claims) == 0 || strings.TrimSpace(row.Reference) == "" {
		return RefundFunding{}, domain.ErrUnavailable
	}
	return RefundFunding{
		Reference: row.Reference, Total: money.String(), Currency: row.Currency,
		Claims: row.Claims, RecordedBy: row.RecordedBy,
		RecordedAt: row.RecordedAt.UTC().Truncate(time.Microsecond),
	}, nil
}

func refundFundingRecordedChange(actor auth.Principal, pack *countrypack.Pack, row storedRefundFunding,
	requestID string,
) HistoryChange {
	return HistoryChange{
		Record: audit.HistoryRecord{
			Target: row.Reference, TargetKind: refundFundingTargetKind, TargetRevision: 1,
			Action: refundFundingRecorded, Actor: actor.ID, Office: string(actor.Office), Outcome: audit.OutcomeSuccess,
			NextState: "recorded", ChangedFields: []string{refundFundingClaimsField, refundFundingTotalField},
			Purpose: refundFundingPurpose, BasisReference: pack.Edition,
			Channel: channelForPaymentActor(actor), CorrelationReference: requestID,
		},
		After: row,
	}
}

func refundClaimQueuedChange(actor auth.Principal, pack *countrypack.Pack, before, after RefundClaim,
	requestID string,
) HistoryChange {
	return HistoryChange{
		Record: audit.HistoryRecord{
			Target: after.Reference, TargetKind: refundClaimKind, TargetRevision: after.Revision,
			PreviousRevision: before.Revision, Action: refundClaimQueuedAction,
			Actor: actor.ID, Office: string(actor.Office), Outcome: audit.OutcomeSuccess,
			PreviousState: before.State, NextState: after.State,
			TaxpayerReference: after.TaxpayerReference,
			ChangedFields:     []string{fieldState, refundFundingRevision},
			BasisReference:    pack.Edition, Channel: channelForPaymentActor(actor),
			CorrelationReference: requestID,
		},
		Before: before, After: after,
	}
}
