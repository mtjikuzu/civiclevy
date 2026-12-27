package accounting

import (
	"context"
	"errors"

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
		entries, err := p.returnEntries(ctx)
		if err != nil {
			return err
		}
		return p.post(ctx, entries, payableReturned)
	}}
}

// Interest grants remain earned. Reverse their transfers into the payable
// alongside the principal, without touching any set-off or later spending.
func (p *refundResolution) returnEntries(ctx context.Context) ([]postingEntry, error) {
	legs, err := p.refundLegs(ctx)
	if err != nil {
		return nil, err
	}
	remaining := p.payable.minor
	var entries []postingEntry
	for _, leg := range legs {
		minor := reversalDebitTotal(leg.lines)
		if leg.reference == refundEntryReference(refundDisbursed, p.key.reference) {
			if minor != p.payable.minor {
				return nil, errors.New("refund settlement does not match payable")
			}
		} else {
			remaining -= minor
		}
		entry, err := p.reverseRefundEntry(leg)
		if err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	if remaining != 0 {
		return nil, errors.New("refund transfers do not match payable")
	}
	return entries, nil
}

func (p *refundResolution) reverseRefundEntry(leg refundLeg) (postingEntry, error) {
	entry := postingEntry{MovementInstruction: MovementInstruction{Kind: refundReversalKind, Source: p.key.source},
		BusinessReference: leg.reference, Reason: p.key.message, ReversesEntryID: &leg.id, EffectiveOn: leg.day}
	lines := leg.lines
	// resolveEntries writes all debits, followed by their credits in the
	// same order. Mirror each original grant and the exact chart leaves.
	n := len(lines) / 2
	if n == 0 || len(lines)%2 != 0 {
		return entry, errors.New("refund journal does not match payable")
	}
	for i, debit := range lines[:n] {
		credit := lines[n+i]
		if debit.side != debitSide || credit.side != creditSide || debit.amountMinor != credit.amountMinor {
			return entry, errors.New("unpaired refund lines")
		}
		amount, err := packMoney(p.poster.pack, debit.amountMinor)
		if err != nil {
			return entry, err
		}
		entry.Parts = append(entry.Parts, postingPart{Amount: amount, TaxType: debit.taxType, BankAccount: debit.bankAccount,
			Credit:   postingTarget{AccountID: debit.accountID, CreditID: debit.creditID},
			original: &originalAccounts{debit: debit.ledgerAccount, credit: credit.ledgerAccount}})
	}
	return entry, nil
}
