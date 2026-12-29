package accounting

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

// RefundReservations handles Payments instructions for reserved refund credit.
type RefundReservations struct {
	Store           *Store
	Pack            *countrypack.Pack
	Clock           clock.Clock
	PublishReserved func(context.Context, pgx.Tx, string, time.Time, RefundReserved) error
	PublishReady    func(context.Context, pgx.Tx, string, time.Time, RefundReady) error
	PublishSettled  func(context.Context, pgx.Tx, string, time.Time, RefundJournal) error
	PublishReturned func(context.Context, pgx.Tx, string, time.Time, RefundJournal) error
	PublishInterest func(context.Context, pgx.Tx, string, time.Time, RefundInterestCredited) error
	PublishOffset   func(context.Context, pgx.Tx, string, time.Time, RefundOffsetApplied) error
	PublishApplied  publishInstructionApplied
	PublishRefusal  publishRefusal
}

const refundResidualPurpose = "refund_residual"

type refundRefusal string

func (r refundRefusal) Error() string { return string(r) }

// Reserve takes the same taxpayer lock as a submitted officer journal.
// The savepoint lets a refusal commit without a partial reservation or lock.
func (s RefundReservations) Reserve(ctx context.Context, eventID string, in *paymentcontract.RefundReservationRequested) error {
	if eventID == "" || in == nil || !paymentcontract.Valid(in) {
		return domain.ErrMalformedPayload
	}
	return s.Store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return s.applyReservation(ctx, tx, eventID, in)
	})
}

func (s RefundReservations) applyReservation(ctx context.Context, tx pgx.Tx, eventID string, in *paymentcontract.RefundReservationRequested) error {
	key := instructionKey{paymentcontract.Source, "refund_reservation_requested", in.RefundReference}
	previous, err := lockRefund(ctx, tx, key.reference)
	if err != nil {
		return err
	}
	at := s.Clock.Now()
	amount, err := s.Pack.Money(in.Amount)
	if err != nil || amount.MinorUnits() == 0 {
		return key.refuse(ctx, tx, eventID, "amount_scale_invalid", refundKind, at, s.PublishRefusal)
	}
	if previous.id != 0 {
		if previous.account == in.AccountReference && previous.minor == amount.MinorUnits() {
			return nil
		}
		return key.refuse(ctx, tx, eventID, "instruction_reference_conflict", refundKind, at, s.PublishRefusal)
	}
	err = pgx.BeginFunc(ctx, tx, func(work pgx.Tx) error {
		return s.reserveCredits(ctx, work, eventID, in, amount.MinorUnits(), at)
	})
	if journalLockViolation(err) {
		err = refundRefusal(domain.ReasonJournalLockActive)
	}
	if reason, ok := errors.AsType[refundRefusal](err); ok {
		return key.refuse(ctx, tx, eventID, reason.Error(), refundKind, at, s.PublishRefusal)
	}
	if err != nil {
		return err
	}
	return s.PublishReserved(ctx, tx, eventID, at, RefundReserved{
		PaymentReply:    PaymentReply{domain.VersionOne("RefundReserved")},
		RefundReference: key.reference, AccountReference: in.AccountReference, Amount: amount.String(),
	})
}

func (s RefundReservations) reserveCredits(ctx context.Context, tx pgx.Tx, eventID string, in *paymentcontract.RefundReservationRequested, minor int64, at time.Time) error {
	request, accountID, err := startRefund(ctx, tx, in, minor, s.Pack.Currency)
	if err != nil {
		return err
	}
	if err := request.change(ctx, tx, approvedState, eventID, at); err != nil {
		return err
	}
	credits, err := refundCredits(ctx, tx, accountID)
	if err != nil {
		return err
	}
	reservations := CreditReservations{Clock: clock.NewFixedClock(at), Actor: paymentcontract.Source}
	for _, credit := range credits {
		part := min(minor, credit.available)
		result, err := reservations.Reserve(ctx, tx, credit.id, refundKind, in.RefundReference, part)
		if err != nil {
			return err
		}
		if result.Refusal != "" {
			return refundRefusal(result.Refusal)
		}
		minor -= part
		if minor == 0 {
			return nil
		}
	}
	return refundRefusal(reservationRefusal)
}

// A pre-approval cancellation only releases reservations. A repeated
// cancellation cannot affect a subsequent journal for the taxpayer.
func (s RefundReservations) cancelReservation(ctx context.Context, p *refundResolution) error {
	if p.root.state == cancelledState {
		return nil
	}
	parts, err := activeRefundParts(ctx, p.tx, p.key.reference, p.root.account)
	if err != nil {
		return err
	}
	at := p.poster.clock.Now()
	if p.root.state != approvedState || len(parts) == 0 {
		return p.key.refuse(ctx, p.tx, p.eventID, "reservation_unknown", refundKind, at, s.PublishRefusal)
	}
	reservations := CreditReservations{Clock: p.poster.clock, Actor: paymentcontract.Source}
	for _, part := range parts {
		if err := reservations.Release(ctx, p.tx, part.ID, part.Revision); err != nil {
			return err
		}
	}
	if err := p.root.change(ctx, p.tx, cancelledState, p.eventID, at); err != nil {
		return err
	}
	applied, err := BuildInstructionApplied(refundCancelled, p.key.reference, p.key.reference)
	if err != nil {
		return err
	}
	return s.PublishApplied(ctx, p.tx, at, applied)
}

// Approval here concerns the system reservation only. The refund claim and
// its approval belong to Payments and never enter the officer work queue.
func (r refundRequest) change(ctx context.Context, tx pgx.Tx, next, eventID string, at time.Time) error {
	if err := r.update(ctx, tx, next); err != nil {
		return err
	}
	return audit.NewWriter(clock.NewFixedClock(at)).WriteLocalHistory(ctx, tx, audit.HistoryRecord{
		Target: r.reference, TargetKind: requestTarget, TargetRevision: r.revision + 1,
		PreviousState: r.state, NextState: next, Action: "refund_reservation_" + next,
		Actor: paymentcontract.Source, Channel: audit.ChannelService, Outcome: audit.OutcomeSuccess,
		CorrelationReference: eventID,
	})
}
