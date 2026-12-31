package payments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

// Refund claim withdrawal route and decided event identifiers.
const (
	RefundClaimWithdrawalPath = RefundClaimPath + "/withdrawal"

	// RefundClaimStateWithdrawn marks a claim closed by its claimant.
	RefundClaimStateWithdrawn = "withdrawn"
	// RefundClaimStateRejected marks a claim closed by a refund checker.
	RefundClaimStateRejected = "rejected"

	// RefundClaimDecidedAction is the event published when a claim closes
	// before approval.
	RefundClaimDecidedAction = "refund_claim_decided"
	// RefundClaimDecidedType is the CloudEvents type for RefundClaimDecided.
	RefundClaimDecidedType = paymentcontract.TypePrefix + RefundClaimDecidedAction
	// SchemaRefundClaimDecided names the version 1 decided payload.
	SchemaRefundClaimDecided = "RefundClaimDecided"

	refundCancelledMessage       = "refund_cancelled"
	refundCancelledSchema        = "RefundCancelled"
	refundCancellationAnswered   = "refund_claim_cancellation_answered"
	refundStatePointer           = "/state"
	refundInvalidStateDetail     = "Only an unapproved refund claim can be closed."
	refundCreditReferenceField   = "credit_reference"
	refundCancellationField      = "cancellation_pending"
	refundClaimDecidedEventToken = RefundClaimDecidedAction + ":"
)

// RefundClaimDecided reports a claim decision, information request or its
// closure before approval.
type RefundClaimDecided struct {
	domain.PayloadSchema
	ClaimReference    string `json:"claim_reference"`
	TaxpayerReference string `json:"taxpayer_reference"`
	State             string `json:"state"`
	RefundReference   string `json:"refund_reference,omitempty"`
	Decision          string `json:"decision,omitempty"`
	Rationale         string `json:"rationale,omitempty"`
	Outcome           string `json:"outcome,omitempty"`
	RequestNumber     int    `json:"request_number,omitempty"`
	NextRole          string `json:"next_role,omitempty"`
	Remaining         int    `json:"remaining,omitempty"`
}

type refundDecision string

const (
	refundDecisionWithdraw refundDecision = "withdraw"
	refundDecisionReject   refundDecision = "reject"
)

func (d refundDecision) state() string {
	if d == refundDecisionReject {
		return RefundClaimStateRejected
	}
	return RefundClaimStateWithdrawn
}

func (s refundClaims) decisionFor(actor auth.Principal) refundDecision {
	if s.checker(actor) {
		return refundDecisionReject
	}
	return refundDecisionWithdraw
}

func refundClosable(state string) bool {
	switch state {
	case refundSubmitted, refundVerifying, refundReserved, refundPendingApproval:
		return true
	default:
		return false
	}
}

func refundClosed(state string) bool {
	return state == RefundClaimStateWithdrawn || state == RefundClaimStateRejected ||
		state == RefundClaimStateSettledBySetOff || state == RefundClaimStatePaid ||
		state == RefundClaimStateReturned
}

func invalidRefundState() error {
	return domain.NewConflict(domain.ReasonInvalidState, refundStatePointer, refundInvalidStateDetail)
}

// close moves an unapproved claim to its terminal state. A claim with a live
// reservation sends its cancellation and waits for the ledger answer. Only a
// verifying claim waiting for held credit had no reservation to cancel.
func (c RefundClaim) waitForHeldCredit() bool {
	return c.State == refundVerifying && c.CreditReference != ""
}

func (c RefundClaim) close(decision refundDecision) (RefundClaim, bool, error) {
	if !refundClosable(c.State) {
		return RefundClaim{}, false, invalidRefundState()
	}
	sendCancellation := !c.waitForHeldCredit()
	c.State = decision.state()
	c.RefusalReason = ""
	c.CreditReference = ""
	c.cancellationPending = sendCancellation
	c.Revision++
	return c, sendCancellation, nil
}

func (s refundClaims) withdrawClaim(ctx context.Context, actor auth.Principal,
	ref string,
) (RefundClaim, error) {
	decision := s.decisionFor(actor)
	var result RefundClaim
	err := s.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		before, err := lockRefundClaim(ctx, tx, ref)
		if err != nil {
			return err
		}
		now := s.clock.Now().UTC().Truncate(time.Microsecond)
		if err := s.authorize(ctx, actor, before, now); err != nil {
			return err
		}
		after, sendCancellation, err := before.close(decision)
		if err != nil {
			return err
		}
		if err := s.applyClosure(ctx, tx, actor, before, after, sendCancellation, now); err != nil {
			return err
		}
		if err := s.refresh(ctx, &after, now); err != nil {
			return err
		}
		after, err = loadRefundClockView(ctx, tx, s.pack, after, now)
		if err != nil {
			return err
		}
		result = after
		return nil
	})
	return result, err
}

func (s refundClaims) applyClosure(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	before, after RefundClaim, sendCancellation bool, at time.Time,
) error {
	if sendCancellation {
		if err := sendRefundCancellation(ctx, tx, before.Reference, at); err != nil {
			return err
		}
	} else if before.waitForHeldCredit() {
		if err := releaseVerification(ctx, tx, before.CreditReference, at); err != nil {
			return err
		}
	}
	if err := updateRefundClaim(ctx, tx, after); err != nil {
		return err
	}
	if err := publishRefundClaimDecided(ctx, tx, after, at); err != nil {
		return err
	}
	fields := []string{instructionStateField, refundCreditReferenceField}
	if sendCancellation {
		fields = append(fields, refundCancellationField)
	}
	return WriteHistory(ctx, tx, s.writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: after.Reference, TargetKind: refundClaimKind, TargetRevision: after.Revision,
			PreviousRevision: before.Revision, Action: refundClaimKind + "_" + after.State,
			Actor: actor.ID, Office: string(actor.Office), Outcome: audit.OutcomeSuccess,
			PreviousState: before.State, NextState: after.State,
			TaxpayerReference: after.TaxpayerReference, ChangedFields: fields,
			BasisReference: s.pack.Edition, Channel: channelForPaymentActor(actor),
		},
		Before: before, After: after,
	})
}

func sendRefundCancellation(ctx context.Context, tx pgx.Tx, ref string, at time.Time) error {
	payload := &paymentcontract.Refund{RefundReference: ref}
	*payload.Marker() = domain.VersionOne(refundCancelledSchema)
	_, err := AppendInstruction(ctx, tx, at, InstructionRequest{
		Message: refundCancelledMessage, Reference: ref, Payload: payload,
	})
	return err
}

func publishRefundClaimDecided(ctx context.Context, tx pgx.Tx, c RefundClaim, at time.Time) error {
	payload := RefundClaimDecided{
		PayloadSchema:     domain.VersionOne(SchemaRefundClaimDecided),
		ClaimReference:    c.Reference,
		TaxpayerReference: c.TaxpayerReference,
		State:             c.State,
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode refund claim decided payload: %w", err)
	}
	return appendPaymentEvent(ctx, tx, Event{
		ID: refundClaimDecidedEventToken + c.Reference, Type: RefundClaimDecidedType,
		Subject: c.Reference, Time: at.UTC(), Data: data,
	}, c.Revision)
}

// answerCancellation unlocks another claim once the ledger has answered the
// cancellation. A refused cancellation carries no live reservation to wait for.
func (s refundClaims) answerCancellation(ctx context.Context, tx pgx.Tx, a InstructionAnswer) error {
	if a.Outcome != InstructionStateAnswered && a.Outcome != InstructionStateRefused {
		return domain.ErrMalformedPayload
	}
	before, err := lockRefundClaim(ctx, tx, a.Reference)
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if !before.cancellationPending || !refundClosed(before.State) {
		return nil
	}
	after := before
	after.cancellationPending = false
	after.Revision++
	if err := updateRefundClaim(ctx, tx, after); err != nil {
		return err
	}
	return WriteHistory(ctx, tx, s.writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: after.Reference, TargetKind: refundClaimKind, TargetRevision: after.Revision,
			PreviousRevision: before.Revision, Action: refundCancellationAnswered,
			TaxpayerReference: after.TaxpayerReference, PreviousState: before.State,
			NextState: after.State, ChangedFields: []string{refundCancellationField},
			Actor: accountingActor, Channel: audit.ChannelService,
			CorrelationReference: a.EventID, Reason: a.Reason,
		},
		Before: before, After: after,
	})
}
