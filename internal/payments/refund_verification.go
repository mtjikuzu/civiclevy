package payments

import (
	"slices"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	verificationKind          = "refund_verification"
	verificationDecisionField = "decision"
	verificationEvidenceField = "evidence_sha256"
	awaitingCredit            = "awaiting_credit"
	verificationOpen          = "open"
	verificationPending       = "pending_approval"
	verificationReleasing     = "releasing"
	verificationReleased      = "released"
	verificationDeclined      = "declined"
	decisionRelease           = "release"
	decisionDecline           = "decline"
	decisionApprove           = "approve"
	filingHold                = "filing_hold"
)

// RefundFlag identifies an assessed credit that Filing marked for review.
type RefundFlag struct {
	EventID         string
	ReturnReference string
	Version         int
	Amount          string
}

type refundVerification struct {
	Reference       string             `json:"reference"`
	CreditReference string             `json:"credit_reference,omitempty"`
	ReturnReference string             `json:"return_reference,omitempty"`
	Version         int                `json:"version,omitempty"`
	FlaggedAmount   string             `json:"flagged_amount,omitempty"`
	FlagEventID     string             `json:"-"`
	ClaimReference  string             `json:"claim_reference,omitempty"`
	RefusalEventID  string             `json:"-"`
	State           string             `json:"state"`
	Revision        int                `json:"revision"`
	Decision        string             `json:"decision,omitempty"`
	EvidenceSHA256  string             `json:"evidence_sha256,omitempty"`
	Maker           domain.PrincipalID `json:"maker,omitempty"`
	ApprovedBy      domain.PrincipalID `json:"approved_by,omitempty"`
	OpenedAt        time.Time          `json:"opened_at"`
	PauseID         int64              `json:"-"`
	PausedAt        *time.Time         `json:"paused_at,omitempty"`
	ResumedAt       *time.Time         `json:"resumed_at,omitempty"`
	ReleasedAt      *time.Time         `json:"released_at,omitempty"`
}

type verificationDecision struct {
	Revision       int    `json:"revision"`
	Decision       string `json:"decision"`
	EvidenceSHA256 string `json:"evidence_sha256,omitempty"`
}

func (v refundVerification) decide(req verificationDecision, actor domain.PrincipalID) (refundVerification, error) {
	if req.Revision != v.Revision {
		return refundVerification{}, domain.NewConflict(domain.ReasonRevisionConflict, "/revision", "The verification changed.")
	}
	v.Revision++
	if req.Decision == decisionApprove {
		return v.approve(actor)
	}
	if v.State != verificationOpen && v.State != awaitingCredit {
		return refundVerification{}, approvalClosed()
	}
	if req.Decision != decisionRelease && req.Decision != decisionDecline {
		return refundVerification{}, newPayoutValidationError(api.FieldError{Pointer: "/" + verificationDecisionField, Reason: string(domain.CodeInvalid), Detail: "Choose release, decline or approve."})
	}
	if req.Decision == decisionRelease && v.CreditReference == "" {
		return refundVerification{}, domain.NewConflict(domain.ReasonCreditNotPosted, "/credit_reference", "The ledger has not posted this credit.")
	}
	digest, ok := normalizeSHA256(req.EvidenceSHA256)
	if !ok {
		return refundVerification{}, newPayoutValidationError(evidenceRequiredIssue("Supply a SHA-256 digest of the verification evidence."))
	}
	v.Maker, v.Decision, v.EvidenceSHA256, v.State = actor, req.Decision, digest, verificationPending
	return v, nil
}

func (v refundVerification) approve(actor domain.PrincipalID) (refundVerification, error) {
	if v.State != verificationPending {
		return refundVerification{}, approvalClosed()
	}
	if v.Maker == actor {
		return refundVerification{}, domain.NewForbidden(domain.ReasonMakerIsApprover, "/maker", "A different refund officer must approve the decision.")
	}
	v.ApprovedBy = actor
	v.State = verificationDeclined
	if v.Decision == decisionRelease {
		v.State = verificationReleasing
	}
	return v, nil
}

// CheckDecision guards a claim decision while the credit is under review.
func (c RefundClaim) CheckDecision() error {
	if c.State == RefundClaimStateReducing {
		return domain.NewConflict(domain.ReasonInvalidState, refundStatePointer, refundStateDecisionDetail)
	}
	if c.State == refundVerifying {
		return domain.NewConflict(domain.ReasonRefundHoldActive, "/credit_reference", "The claim is waiting for credit verification.")
	}
	return nil
}

func (credit *ReservableCredit) includeUnconfirmed(pack *countrypack.Pack, refs []string) error {
	if len(refs) == 0 {
		return nil
	}
	free, err := pack.MoneyMinor(credit.Free)
	total, totalErr := pack.MoneyMinor(credit.Reservable)
	if err != nil || totalErr != nil || free > total {
		return domain.ErrUnavailable
	}
	credit.Credits = slices.Clone(credit.Credits)
	for i, lot := range credit.Credits {
		if lot.Held || !slices.Contains(refs, lot.CreditReference) {
			continue
		}
		amount, err := pack.MoneyMinor(lot.Amount)
		if err != nil || amount > free {
			return domain.ErrUnavailable
		}
		free -= amount
		credit.Credits[i].Held = true
	}
	available, err := domain.NewMoney(credit.Currency, pack.FractionalDigits, free)
	if err != nil {
		return err
	}
	held, err := domain.NewMoney(credit.Currency, pack.FractionalDigits, total-free)
	if err != nil {
		return err
	}
	credit.Free, credit.Held = available.String(), held.String()
	return nil
}
