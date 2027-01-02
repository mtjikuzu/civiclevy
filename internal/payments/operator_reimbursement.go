package payments

import (
	"crypto/sha256"
	"encoding/hex"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Operator reimbursement API paths, states and audit actions.
const (
	OperatorReimbursementsPath = "/api/v1/operator-reimbursements"
	OperatorReimbursementPath  = OperatorReimbursementsPath + "/{reimbursement}"

	OperatorReimbursementStatePending   = "pending"
	OperatorReimbursementStateConfirmed = "confirmed"
	OperatorReimbursementStateCancelled = "cancelled"

	operatorReimbursementTargetKind        = "operator_reimbursement"
	operatorReimbursementPurpose           = "operator_reimbursement"
	operatorReimbursementRequestedAction   = "operator_reimbursement_requested"
	operatorReimbursementConfirmedAction   = "operator_reimbursement_confirmed"
	operatorReimbursementClaimsPointer     = "/claims"
	operatorReimbursementAccountPointer    = "/payout_account_reference"
	operatorReimbursementCommissionPointer = "/commission"
	operatorReimbursementAccountDetail     = "Supply a verified payout account."
	operatorReimbursementNotOperatorDetail = "Only the claims' operator may claim reimbursement."
	operatorReimbursementClaimOwnerDetail  = "The claim belongs to another operator."
	operatorReimbursementClaimPaidDetail   = "The claim has already been paid or claimed."
	operatorReimbursementClaimExitDetail   = "The claim's exit must be validated before reimbursement."
	operatorReimbursementClaimQueuedDetail = "The claim already has a payout in progress."
	operatorReimbursementNoAmountDetail    = "The claim has no positive refundable VAT."
	operatorReimbursementCommissionDetail  = "The operator's commission exceeds the pack cap."
	operatorReimbursementConfirmField      = "confirmed_at"
	operatorReimbursementClaimsField       = "claims"
	operatorReimbursementOperatorField     = "operator"
	operatorReimbursementTotalField        = "total"
	operatorReimbursementAccountField      = "payout_account_reference"
	operatorReimbursementReferenceTag      = "ORR-"
	operatorReimbursementEndToEndPrefix    = "ORR-"
)

// CreateOperatorReimbursementRequest claims one reimbursement for a list of
// the calling operator's validated claims and names the destination account.
type CreateOperatorReimbursementRequest struct {
	PayoutAccountReference string   `json:"payout_account_reference"`
	Claims                 []string `json:"claims"`
}

// OperatorReimbursementClaim is one claim line in an operator reimbursement.
type OperatorReimbursementClaim struct {
	ClaimReference string `json:"claim_reference"`
	Amount         string `json:"amount"`
}

// OperatorReimbursement is one operator's claim for a single payout over its
// validated claims.
type OperatorReimbursement struct {
	Reference              string                       `json:"reference"`
	State                  string                       `json:"state"`
	Operator               string                       `json:"operator"`
	PayoutAccountReference string                       `json:"payout_account_reference"`
	PayoutBatchReference   string                       `json:"payout_batch_reference"`
	PayoutInstructionState string                       `json:"payout_instruction_state,omitempty"`
	Total                  string                       `json:"total"`
	Currency               string                       `json:"currency"`
	Claims                 []OperatorReimbursementClaim `json:"claims"`
	Revision               int                          `json:"revision"`
	CreatedAt              time.Time                    `json:"created_at"`
	ConfirmedAt            *time.Time                   `json:"confirmed_at,omitempty"`
}

type storedOperatorReimbursement struct {
	Reference              string
	Operator               string
	SubmittedBy            string
	PayoutAccountReference string
	TotalMinor             int64
	Currency               string
	FractionalDigits       int
	State                  string
	ConfirmedAt            *time.Time
	Revision               int
	CreatedAt              time.Time
}

type storedOperatorReimbursementClaim struct {
	Claim       string
	AmountMinor int64
}

func normalizeOperatorReimbursementRequest(req CreateOperatorReimbursementRequest) (CreateOperatorReimbursementRequest, []api.FieldError) {
	req.PayoutAccountReference = strings.TrimSpace(req.PayoutAccountReference)
	claims, issues := normalizeClaimReferences(req.Claims)
	req.Claims = claims
	if req.PayoutAccountReference == "" {
		issues = append(issues, api.FieldError{
			Pointer: operatorReimbursementAccountPointer, Reason: paymentReasonRequired,
			Detail: operatorReimbursementAccountDetail,
		})
	}
	return req, issues
}

func operatorClaimPointer(index int) string {
	return operatorReimbursementClaimsPointer + "/" + strconv.Itoa(index)
}

func operatorReimbursementNotClaimOperator(pointer, detail string) error {
	return domain.NewForbidden(domain.ReasonNotClaimOperator, pointer, detail)
}

func operatorReimbursementClaimRefusal(row storedTouristClaim, actor domain.PrincipalID,
	pointer string,
) error {
	if row.OperatorPrincipal == "" || row.OperatorPrincipal != string(actor) {
		return operatorReimbursementNotClaimOperator(pointer, operatorReimbursementClaimOwnerDetail)
	}
	switch row.State {
	case TouristClaimStateExitValidated:
		if row.PayoutMode != countrypack.TouristRefundPayoutOperator {
			return domain.NewConflict(domain.ReasonInvalidState, pointer,
				"Only claims with the operator payout mode can be reimbursed.")
		}
		return nil
	case TouristClaimStatePaid:
		return domain.NewConflict(domain.ReasonClaimAlreadyPaid, pointer,
			operatorReimbursementClaimPaidDetail)
	case TouristClaimStatePayoutQueued:
		return domain.NewConflict(domain.ReasonInvalidState, pointer,
			operatorReimbursementClaimQueuedDetail)
	default:
		return domain.NewConflict(domain.ReasonExitNotValidated, pointer,
			operatorReimbursementClaimExitDetail)
	}
}

func operatorReimbursementTotal(claims []storedOperatorReimbursementClaim) (int64, error) {
	if len(claims) == 0 {
		return 0, domain.ErrUnavailable
	}
	total := int64(0)
	for _, claim := range claims {
		if claim.Claim == "" || claim.AmountMinor <= 0 || claim.AmountMinor > math.MaxInt64-total {
			return 0, domain.ErrUnavailable
		}
		total += claim.AmountMinor
	}
	return total, nil
}

func operatorReimbursementEndToEndID(reference string) string {
	if len(reference) <= 35 {
		return reference
	}
	sum := sha256.Sum256([]byte(reference))
	return operatorReimbursementEndToEndPrefix + hex.EncodeToString(sum[:16])
}

func operatorReimbursementView(row storedOperatorReimbursement,
	claims []storedOperatorReimbursementClaim, batchReference string,
) (OperatorReimbursement, error) {
	total, err := domain.NewMoney(row.Currency, row.FractionalDigits, row.TotalMinor)
	if err != nil || row.Reference == "" || row.State == "" || row.Operator == "" ||
		row.PayoutAccountReference == "" || row.Revision < 1 {
		return OperatorReimbursement{}, domain.ErrUnavailable
	}
	items := make([]OperatorReimbursementClaim, 0, len(claims))
	for _, claim := range claims {
		money, err := domain.NewMoney(row.Currency, row.FractionalDigits, claim.AmountMinor)
		if err != nil || claim.Claim == "" || claim.AmountMinor <= 0 {
			return OperatorReimbursement{}, domain.ErrUnavailable
		}
		items = append(items, OperatorReimbursementClaim{
			ClaimReference: claim.Claim, Amount: money.String(),
		})
	}
	sum, err := operatorReimbursementTotal(claims)
	if err != nil || sum != row.TotalMinor {
		return OperatorReimbursement{}, domain.ErrUnavailable
	}
	view := OperatorReimbursement{
		Reference: row.Reference, State: row.State, Operator: row.Operator,
		PayoutAccountReference: row.PayoutAccountReference,
		PayoutBatchReference:   batchReference, Total: total.String(),
		Currency: row.Currency, Claims: items, Revision: row.Revision,
		CreatedAt: row.CreatedAt.UTC().Truncate(time.Microsecond),
	}
	if row.ConfirmedAt != nil {
		at := row.ConfirmedAt.UTC().Truncate(time.Microsecond)
		view.ConfirmedAt = &at
	}
	return view, nil
}

func operatorReimbursementCommissionIssue(commission string,
	capValue domain.Decimal,
) (api.FieldError, bool, error) {
	above, err := refundOperatorCommissionAboveCap(commission, capValue)
	if err != nil {
		return api.FieldError{}, false, err
	}
	if !above {
		return api.FieldError{}, false, nil
	}
	return api.FieldError{
		Pointer: operatorReimbursementCommissionPointer,
		Reason:  reasonRefundOperatorCommissionAboveCap,
		Detail:  operatorReimbursementCommissionDetail,
	}, true, nil
}

func operatorReimbursementPayingAccount(pack *countrypack.Pack) (string, error) {
	return touristPayingAccount(pack)
}
