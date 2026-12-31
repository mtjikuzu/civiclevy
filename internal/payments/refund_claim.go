package payments

import (
	"fmt"
	"slices"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const (
	refundClaimKind   = "refund_claim"
	refundClaimOpened = "refund_claim_opened"
	// RefundIntakeDeregistration marks a claim opened for a registry closure
	// refund request.
	RefundIntakeDeregistration = "deregistration"
	refundAmountPointer        = "/amount"
	refundPayoutPointer        = "/payout_account_reference"
	refundSubmitted            = "submitted"
	refundVerifying            = "verifying"
	refundReserved             = "reserved"
	refundRefused              = "refused"
	refundMandateDetail        = "No current mandate allows a refund request for this tax type."
	refundPendingApproval      = "pending_approval"
	// RefundClaimStateReducing awaits Accounting confirmation of a lower reservation.
	RefundClaimStateReducing = "reducing"
	refundApproved           = "approved"
	refundRejected           = "rejected"
	refundCarriedForward     = "carried_forward"
)

// RefundClaimRequest names the destination and the amount in pack currency.
type RefundClaimRequest struct {
	Amount                 string `json:"amount"`
	PayoutAccountReference string `json:"payout_account_reference"`
}

// RefundClaim shows the requested amount alongside the current ledger limits.
type RefundClaim struct {
	Reference              string             `json:"reference"`
	TaxpayerReference      string             `json:"taxpayer_reference"`
	AccountReference       string             `json:"account_reference"`
	TaxType                string             `json:"tax_type"`
	PayoutAccountReference string             `json:"payout_account_reference"`
	Amount                 string             `json:"amount"`
	Currency               string             `json:"currency"`
	ReservableCredit       string             `json:"reservable_credit"`
	HeldCredit             string             `json:"held_credit"`
	RefundableNetCredit    string             `json:"refundable_net_credit"`
	CreditReference        string             `json:"credit_reference,omitempty"`
	VerificationReference  string             `json:"verification_reference,omitempty"`
	PauseReason            string             `json:"pause_reason,omitempty"`
	State                  string             `json:"state"`
	ApprovedBySystem       bool               `json:"approved_by_system,omitempty"`
	RefusalReason          string             `json:"refusal_reason,omitempty"`
	JournalLockRequest     string             `json:"journal_lock_request,omitempty"`
	NextRole               string             `json:"next_role,omitempty"`
	Remaining              int                `json:"remaining,omitempty"`
	CreatedAt              time.Time          `json:"created_at"`
	DueDay                 string             `json:"due_day"`
	NetAgeDays             int                `json:"net_age_days"`
	Pauses                 []RefundClockPause `json:"pauses"`
	Revision               int                `json:"revision"`

	SetOffs             []paymentcontract.LiabilityAmount `json:"set_offs,omitempty"`
	NetResidual         string                            `json:"net_residual,omitempty"`
	VoucherNumber       string                            `json:"voucher_number,omitempty"`
	EnrichmentReference string                            `json:"enrichment_reference,omitempty"`
	EnrichmentAnswer    string                            `json:"enrichment_answer,omitempty"`

	Intake                string `json:"-"`
	CaseReference         string `json:"-"`
	RegistrationReference string `json:"-"`
	RefundReference       string `json:"-"`

	amountMinor         int64  `json:"-"`
	fractionalDigits    int    `json:"-"`
	residualMinor       *int64 `json:"-"`
	cancellationPending bool   `json:"-"`
	heldReturn          string `json:"-"`
	heldVersion         int    `json:"-"`
}

func refundPayoutEligible(state string) error {
	switch state {
	case PayoutAccountStateVerified:
		return nil
	case PayoutAccountStateSuspended:
		return domain.NewConflict(domain.ReasonAccountSuspended, refundPayoutPointer, "The payout account is suspended.")
	case PayoutAccountStateCoolingOff:
		return domain.NewConflict(domain.ReasonPayoutAccountCoolingOff, refundPayoutPointer, "The payout account is still cooling off.")
	default:
		return domain.NewConflict(domain.ReasonPayoutAccountUnverified, refundPayoutPointer, "Choose a verified payout account.")
	}
}

func (c RefundClaim) checkScope(scope AccountScope, actor domain.PrincipalID, day string) error {
	if actor != "" && scope.Owner == actor {
		return nil
	}
	denied := domain.ErrNotFound
	for _, m := range scope.Mandates {
		if m.Client != c.TaxpayerReference || m.RepresentativePrincipal != actor {
			continue
		}
		if coversRefund(m, c.TaxType, day) {
			return nil
		}
		denied = domain.NewForbidden(domain.ReasonMandateActionMissing, "/mandate", refundMandateDetail)
	}
	return denied
}

func coversRefund(m AccountMandate, taxType, day string) bool {
	return coversRefundAction(m, day) && (len(m.TaxTypes) == 0 || slices.Contains(m.TaxTypes, taxType))
}

func coversRefundAction(m AccountMandate, day string) bool {
	return m.State == mandateStateAccepted && m.EndedAt == nil && m.ValidFrom != "" && m.ValidFrom <= day && day < m.ValidUntil &&
		slices.Contains(m.Actions, "request_refund")
}

func (c *RefundClaim) evaluate(pack *countrypack.Pack, credit ReservableCredit) (int64, error) {
	policy, ok, err := RefundPolicyFor(pack, c.TaxType)
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, newPayoutValidationError(api.FieldError{Pointer: "/account", Reason: "tax_type_not_refundable", Detail: "This tax type does not allow refunds."})
	}
	amount, err := pack.Money(c.Amount)
	if err != nil {
		return 0, refundAmountError(string(domain.CodeInvalid), "Supply a positive amount in the account currency.")
	}
	if amount.MinorUnits() == 0 || amount.MinorUnits() < policy.PayoutFloorMinor {
		return 0, refundAmountError("below_refund_floor", "The amount is below the refund floor for this tax type.")
	}
	c.Amount = amount.String()
	return amount.MinorUnits(), c.checkCredit(pack, credit, amount.MinorUnits())
}

func refundAmountError(reason, detail string) error {
	return newPayoutValidationError(api.FieldError{Pointer: refundAmountPointer, Reason: reason, Detail: detail})
}

type refundLimits struct {
	reservable, free, net int64
}

func (c *RefundClaim) limits(pack *countrypack.Pack, credit ReservableCredit) (refundLimits, error) {
	reservable, err := pack.MoneyMinor(credit.Reservable)
	free, freeErr := pack.MoneyMinor(credit.Free)
	held, heldErr := pack.MoneyMinor(credit.Held)
	net, netErr := pack.MoneyMinor(c.RefundableNetCredit)
	if err != nil || freeErr != nil || heldErr != nil || netErr != nil || reservable-free != held {
		return refundLimits{}, domain.ErrUnavailable
	}
	c.ReservableCredit, c.HeldCredit = credit.Reservable, credit.Held
	return refundLimits{reservable: reservable, free: free, net: net}, nil
}

func (c *RefundClaim) checkCredit(pack *countrypack.Pack, credit ReservableCredit, amount int64) error {
	limits, err := c.limits(pack, credit)
	if err != nil {
		return err
	}
	switch {
	case amount > limits.reservable:
		return c.aboveCeiling("amount_above_reservable_credit")
	case amount > limits.net:
		return c.aboveCeiling("amount_above_refundable_credit")
	}
	return c.submitOrWait(credit, amount, limits.free)
}

func (c *RefundClaim) submitOrWait(credit ReservableCredit, amount, free int64) error {
	if amount <= free {
		c.State = refundSubmitted
		return nil
	}
	return c.waitForCredit(credit)
}

func (c *RefundClaim) waitForCredit(credit ReservableCredit) error {
	// Follow the ledger's lot order when more than one hold is active.
	for _, lot := range credit.Credits {
		if lot.Held && lot.CreditReference != "" {
			c.State, c.CreditReference = refundVerifying, lot.CreditReference
			c.heldReturn, c.heldVersion = lot.ReturnReference, lot.Version
			return nil
		}
	}
	return domain.ErrUnavailable
}

func (c RefundClaim) aboveCeiling(reason string) error {
	return refundAmountError(reason, fmt.Sprintf("reservable_credit=%s (held_credit=%s), refundable_net_credit=%s",
		c.ReservableCredit, c.HeldCredit, c.RefundableNetCredit))
}
