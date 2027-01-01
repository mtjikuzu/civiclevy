package payments

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

// Tourist payout route, states and event identifiers.
const (
	TouristClaimPayoutPath = TouristClaimPath + "/payout"
	TouristClaimPaidAction = "tourist_claim_paid"
	TouristClaimPaidType   = paymentcontract.TypePrefix + TouristClaimPaidAction
	SchemaTouristClaimPaid = "TouristClaimPaid"

	touristRefundPaidMessage    = "tourist_refund_paid"
	touristRefundPaidSchema     = "TouristRefundPaid"
	touristRefundPurpose        = "refund"
	touristPayoutQueuedAction   = "tourist_claim_payout_queued"
	touristPayoutReturnedAction = "tourist_payout_returned"
	touristPayoutPaidAction     = TouristClaimPaidAction
	touristPayoutAuditPurpose   = "tourist_payout"
	fieldPayingAccount          = "paying_account"

	payoutAccountPointer   = "/payout_account_reference"
	payoutEvidenceDetail   = "Supply the 64-digit hexadecimal SHA-256 hash of the payment evidence."
	payoutAccountDetail    = "Supply a verified payout account."
	payoutExitDetail       = "The claim's exit must be validated before payout."
	payoutInspectionDetail = "The claim waits for a customs inspection before it can be paid."
	payoutPaidDetail       = "The claim has already been paid."
	payoutQueuedDetail     = "The claim already has a payout in progress."
	payoutCashCapDetail    = "The cash desk payout exceeds the pack's cash cap."
)

// TouristPayoutRequest records a payout confirmation or a bank destination.
type TouristPayoutRequest struct {
	EvidenceSHA256         string `json:"evidence_sha256,omitempty"`
	PayoutAccountReference string `json:"payout_account_reference,omitempty"`
}

// TouristClaimPaid announces that a validated claim was paid.
type TouristClaimPaid struct {
	SchemaID       string `json:"schema_id"`
	SchemaVersion  int    `json:"schema_version"`
	ClaimReference string `json:"claim_reference"`
	Amount         string `json:"amount"`
	PayoutMode     string `json:"payout_mode"`
	PayingAccount  string `json:"paying_account"`
}

type touristPayoutPlan struct {
	evidence    bool
	account     bool
	confirmPaid bool
}

func touristPayoutPlanFor(mode string) (touristPayoutPlan, bool) {
	switch mode {
	case countrypack.TouristRefundPayoutCard:
		return touristPayoutPlan{evidence: true, confirmPaid: true}, true
	case countrypack.TouristRefundPayoutCashDesk:
		return touristPayoutPlan{evidence: true, confirmPaid: true}, true
	case countrypack.TouristRefundPayoutBankTransfer, countrypack.TouristRefundPayoutOperator:
		return touristPayoutPlan{account: true}, true
	default:
		return touristPayoutPlan{}, false
	}
}

func validateTouristPayoutRequest(mode string, req TouristPayoutRequest) (TouristPayoutRequest, []api.FieldError) {
	req.EvidenceSHA256 = strings.TrimSpace(req.EvidenceSHA256)
	req.PayoutAccountReference = strings.TrimSpace(req.PayoutAccountReference)
	plan, ok := touristPayoutPlanFor(mode)
	if !ok {
		return req, []api.FieldError{{
			Pointer: "/payout_mode", Reason: "payout_mode_unknown",
			Detail: "Choose a configured payout mode.",
		}}
	}
	var issues []api.FieldError
	if plan.evidence {
		evidence, valid := normalizeEvidenceSHA256(req.EvidenceSHA256)
		if !valid {
			issues = append(issues, evidenceRequiredIssue(payoutEvidenceDetail))
			evidence = ""
		}
		req.EvidenceSHA256 = evidence
	}
	if plan.account && req.PayoutAccountReference == "" {
		issues = append(issues, api.FieldError{
			Pointer: payoutAccountPointer, Reason: "required", Detail: payoutAccountDetail,
		})
	}
	return req, issues
}

// touristPayingAccount returns the pack's refund-purpose bank account used as
// the paying account on the ledger instruction.
func touristPayingAccount(pack *countrypack.Pack) (string, error) {
	if pack == nil {
		return "", domain.ErrUnavailable
	}
	for _, account := range pack.Accounting.BankAccounts {
		if account.Purpose == touristRefundPurpose {
			return account.Code, nil
		}
	}
	return "", domain.ErrUnavailable
}

func touristCashCapExceeded(pack *countrypack.Pack, mode string, amountMinor int64) (bool, error) {
	if pack == nil {
		return false, domain.ErrUnavailable
	}
	if mode != countrypack.TouristRefundPayoutCashDesk {
		return false, nil
	}
	capMinor, err := pack.MoneyMinor(pack.Payments.TouristRefunds.CashCap)
	if err != nil {
		return false, domain.ErrUnavailable
	}
	return amountMinor > capMinor, nil
}

func touristPayoutRefusal(row storedTouristClaim) error {
	switch row.State {
	case TouristClaimStateExitValidated:
		return nil
	case TouristClaimStatePaid:
		return domain.NewConflict(domain.ReasonClaimAlreadyPaid, borderStatePointer, payoutPaidDetail)
	case TouristClaimStatePayoutQueued:
		return domain.NewConflict(domain.ReasonInvalidState, borderStatePointer, payoutQueuedDetail)
	case TouristClaimStateInspectionRequired:
		return domain.NewConflict(domain.ReasonInspectionPending, borderStatePointer, payoutInspectionDetail)
	default:
		return domain.NewConflict(domain.ReasonExitNotValidated, borderStatePointer, payoutExitDetail)
	}
}

func touristPayoutEndToEndID(reference string) string {
	if len(reference) <= 35 {
		return reference
	}
	sum := sha256.Sum256([]byte(reference))
	return "TR-" + hex.EncodeToString(sum[:16])
}

func touristClaimPaidPayload(claim TouristClaim, amount, payingAccount string) TouristClaimPaid {
	return TouristClaimPaid{
		SchemaID: SchemaTouristClaimPaid, SchemaVersion: 1,
		ClaimReference: claim.Reference, Amount: amount,
		PayoutMode: claim.PayoutMode, PayingAccount: payingAccount,
	}
}
