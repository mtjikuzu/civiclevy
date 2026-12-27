package accounting

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const (
	refundCancelled    = "refund_cancelled"
	refundFailed       = "refund_failed"
	refundRecalled     = "refund_recalled"
	refundReversalKind = "refund_reversal"
	payableReturned    = "returned"
	payableSettled     = "settled"
)

// Return handles the reference-only Payments instructions. Cancellation can
// race approval, so decide which credit to restore only after locking the root.
func (s RefundReservations) Return(ctx context.Context, service *Service, eventID, action, reference string) error {
	if eventID == "" || !paymentcontract.Valid(&paymentcontract.Refund{RefundReference: reference}) {
		return domain.ErrMalformedPayload
	}
	if action != refundCancelled && action != refundFailed && action != refundRecalled {
		return domain.ErrMalformedPayload
	}
	key := instructionKey{paymentcontract.Source, action, reference}
	return s.Store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		post, err := s.lockResolution(ctx, tx, service, key, eventID)
		if err != nil {
			return err
		}
		return s.applyReturn(ctx, post)
	})
}

func (s RefundReservations) applyReturn(ctx context.Context, p *refundResolution) error {
	at := p.poster.clock.Now()
	refuse := func(reason string) error {
		return p.key.refuse(ctx, p.tx, p.eventID, reason, refundKind, at, s.PublishRefusal)
	}
	switch {
	case p.payable.state == payableReturned:
		replay, err := p.sameReturnDelivery(ctx)
		if err != nil || replay {
			return err
		}
		return refuse("refund_already_returned")
	case p.key.message == refundCancelled && p.payable.state == "":
		return s.cancelReservation(ctx, p)
	case p.key.message == refundRecalled:
		if p.payable.state != payableSettled || p.root.state != completedState {
			return refuse("reservation_unknown")
		}
	case p.payable.state != payableRaised || p.root.state != approvedState:
		return refuse("reservation_unknown")
	}
	if err := p.poster.service.DispatchMovement(ctx, MovementInstruction{
		Kind: refundReversalKind, Source: p.key.source, resolution: p,
	}); err != nil {
		return err
	}
	return s.PublishReturned(ctx, p.tx, p.eventID, at, RefundJournal{
		PaymentReply:    PaymentReply{domain.VersionOne("RefundReturned")},
		RefundReference: p.key.reference, JournalReference: p.journal.Reference,
	})
}

// RefundReversalHandler reverses only the refund legs. A paid cheque needs
// both the cash and payable entries in the same return journal.
func RefundReversalHandler() MovementHandler {
	return MovementHandler{Kind: refundReversalKind, Handle: func(ctx context.Context, in MovementInstruction) error {
		p := in.resolution
		if p == nil {
			return domain.ErrMalformedPayload
		}
		legs := []string{refundApproved}
		if p.payable.state == payableSettled {
			legs = []string{refundDisbursed, refundApproved}
		}
		var entries []postingEntry
		for _, leg := range legs {
			entry, err := p.reverseRefundEntry(ctx, refundEntryReference(leg, p.key.reference))
			if err != nil {
				return err
			}
			entries = append(entries, entry)
		}
		return p.post(ctx, entries, payableReturned)
	}}
}
