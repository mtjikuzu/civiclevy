package payments

import (
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	// PayoutInstructionOutcomePath records an officer's payout outcome.
	PayoutInstructionOutcomePath = "/api/v1/payout-instructions/{instruction}/outcome"

	// PayoutOutcomeFailed marks a sent instruction the bank rejected.
	PayoutOutcomeFailed = "failed"
	// PayoutOutcomeUnclaimed marks a settled payout the payee did not claim.
	PayoutOutcomeUnclaimed = "unclaimed"
	// PayoutOutcomeWrittenBack marks a settled payout written back by its bank.
	PayoutOutcomeWrittenBack = "written_back"
	// PayoutOutcomeRecalled is the recorded state name for a recalled payout.
	PayoutOutcomeRecalled = "recalled"

	refundFailedMessage   = "refund_failed"
	refundRecalledMessage = "refund_recalled"
	refundFailedSchema    = "RefundFailed"
	refundRecalledSchema  = "RefundRecalled"

	payoutOutcomePointer       = "/outcome"
	payoutOutcomeStatePointer  = "/state"
	payoutOutcomeUnknownDetail = "Choose failed, unclaimed or written_back."
	payoutAlreadySettledDetail = "The payout instruction already has an outcome."
	payoutOutcomeInvalidDetail = "This outcome is unavailable in the instruction's current state."
	payoutOutcomeReasonDefault = "payout_returned"

	// RefundClaimReturnedAction is recorded when a payout returns to credit.
	RefundClaimReturnedAction = "refund_claim_returned"
	// PayoutAccountSuspendedAction records a return suspension on an account.
	PayoutAccountSuspendedAction = "payout_account_suspended"
	// RefundReturnedNotifiedAction is published when a payout returns to credit.
	RefundReturnedNotifiedAction = "refund_returned_notified"
	// RefundReturnedNotifiedType is the CloudEvents type of that notice.
	RefundReturnedNotifiedType = "io.civiclevy.payments." + RefundReturnedNotifiedAction
	// SchemaRefundReturnedNotified names the version 1 notice payload.
	SchemaRefundReturnedNotified = "RefundReturnedNotified"
)

// PayoutOutcomeRequest records an officer's payout outcome and bank reason.
type PayoutOutcomeRequest struct {
	Outcome string `json:"outcome"`
	Reason  string `json:"reason,omitempty"`
}

type payoutOutcomeDecision struct {
	from, to   string
	action     string
	message    string
	schema     string
	stateLabel string
}

func payoutOutcomeIssue() error {
	return newFieldValidationError(api.FieldError{
		Pointer: payoutOutcomePointer, Reason: string(domain.ReasonOutcomeUnknown),
		Detail: payoutOutcomeUnknownDetail,
	})
}

func normalizePayoutOutcome(raw string) (payoutOutcomeDecision, error) {
	value := strings.NewReplacer(" ", "_", "-", "_").Replace(strings.ToLower(strings.TrimSpace(raw)))
	switch value {
	case PayoutOutcomeFailed:
		return payoutOutcomeDecision{
			from: PayoutInstructionStateSent, to: PayoutInstructionStateFailed,
			action: payoutInstructionFailedAction, message: refundFailedMessage,
			schema: refundFailedSchema, stateLabel: PayoutOutcomeFailed,
		}, nil
	case PayoutOutcomeUnclaimed:
		return payoutOutcomeDecision{
			from: PayoutInstructionStateSettled, to: PayoutInstructionStateUnclaimed,
			action: payoutInstructionUnclaimedAction, message: refundRecalledMessage,
			schema: refundRecalledSchema, stateLabel: PayoutOutcomeUnclaimed,
		}, nil
	case PayoutOutcomeWrittenBack, PayoutOutcomeRecalled:
		return payoutOutcomeDecision{
			from: PayoutInstructionStateSettled, to: PayoutInstructionStateRecalled,
			action: payoutInstructionRecalledAction, message: refundRecalledMessage,
			schema: refundRecalledSchema, stateLabel: PayoutOutcomeRecalled,
		}, nil
	default:
		return payoutOutcomeDecision{}, payoutOutcomeIssue()
	}
}

func payoutOutcomeStateConflict() error {
	return domain.NewConflict(domain.ReasonPayoutAlreadySettled,
		payoutOutcomeStatePointer, payoutAlreadySettledDetail)
}

func payoutOutcomeInvalidState() error {
	return domain.NewConflict(domain.ReasonInvalidState,
		payoutOutcomeStatePointer, payoutOutcomeInvalidDetail)
}

func payoutInstructionTerminal(state string) bool {
	switch state {
	case PayoutInstructionStateFailed, PayoutInstructionStateRecalled,
		PayoutInstructionStateUnclaimed:
		return true
	default:
		return false
	}
}
