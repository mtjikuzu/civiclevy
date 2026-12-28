package accounting

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const (
	refundReductionAction  = "refund_reservation_reduced"
	refundReductionInvalid = "refund_reduction_invalid"
	amountMinorKey         = "amount_minor"
)

type reductionPlan struct {
	parts  []refundPart
	total  int64
	replay bool
}

// Reduce lowers the credit reserved for one refund reference. It takes the
// same locks as a reservation, releases the difference from the most recent
// reservations back, and keeps the refund's reference and journal lock.
func (s RefundReservations) Reduce(ctx context.Context, eventID string, in *paymentcontract.RefundReservationReduced) error {
	if eventID == "" || in == nil || !paymentcontract.Valid(in) {
		return domain.ErrMalformedPayload
	}
	return s.Store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return s.applyReduction(ctx, tx, eventID, in)
	})
}

func (s RefundReservations) applyReduction(ctx context.Context, tx pgx.Tx, eventID string, in *paymentcontract.RefundReservationReduced) error {
	key := instructionKey{paymentcontract.Source, refundReductionAction, in.RefundReference}
	root, err := lockRefund(ctx, tx, key.reference)
	if err != nil {
		return err
	}
	at := s.Clock.Now().UTC().Truncate(time.Microsecond)
	amount, err := s.Pack.Money(in.Amount)
	if err != nil {
		return key.refuse(ctx, tx, eventID, "amount_scale_invalid", refundKind, at, s.PublishRefusal)
	}
	plan, err := s.planReduction(ctx, tx, key.reference, root, amount.MinorUnits())
	if reason, ok := errors.AsType[refundRefusal](err); ok {
		return key.refuse(ctx, tx, eventID, reason.Error(), refundKind, at, s.PublishRefusal)
	}
	if err != nil {
		return err
	}
	if plan.replay {
		return nil
	}
	if err := s.applyReductionPlan(ctx, tx, root, plan, amount.MinorUnits(), eventID, at); err != nil {
		return err
	}
	return s.PublishReserved(ctx, tx, eventID, at, RefundReserved{
		PaymentReply:    PaymentReply{domain.VersionOne("RefundReserved")},
		RefundReference: key.reference, AccountReference: root.account, Amount: amount.String(),
	})
}

func (s RefundReservations) planReduction(ctx context.Context, tx pgx.Tx, reference string, root refundRequest, minor int64) (reductionPlan, error) {
	if root.id == 0 {
		return reductionPlan{}, refundRefusal("reservation_unknown")
	}
	_, applied, err := previousSetOff(ctx, tx, root.id)
	if err != nil {
		return reductionPlan{}, err
	}
	if applied {
		return reductionPlan{}, refundRefusal(refundReductionInvalid)
	}
	if root.state != approvedState {
		return reductionPlan{}, refundRefusal("reservation_unknown")
	}
	if minor <= 0 {
		return reductionPlan{}, refundRefusal(refundReductionInvalid)
	}
	if err := lockRefundAccount(ctx, tx, root.account, s.Pack.Currency); err != nil {
		return reductionPlan{}, err
	}
	parts, err := activeRefundParts(ctx, tx, reference, root.account)
	if err != nil {
		return reductionPlan{}, err
	}
	if len(parts) == 0 {
		return reductionPlan{}, refundRefusal("reservation_unknown")
	}
	plan := reductionPlan{parts: parts}
	for _, part := range parts {
		plan.total += part.amount
	}
	if minor >= plan.total {
		return currentAmountReduction(ctx, tx, root.id, minor, plan)
	}
	slices.SortFunc(plan.parts, func(a, b refundPart) int { return cmp.Compare(b.ID, a.ID) })
	return plan, nil
}

// An instruction matching the amount already booked is a replay if that
// reduction was applied earlier; otherwise it is not a lower amount.
func currentAmountReduction(ctx context.Context, tx pgx.Tx, refundID, minor int64, plan reductionPlan) (reductionPlan, error) {
	if minor != plan.total {
		return reductionPlan{}, refundRefusal(refundReductionInvalid)
	}
	applied, err := reductionAlreadyApplied(ctx, tx, refundID, minor)
	if err != nil {
		return reductionPlan{}, err
	}
	if !applied {
		return reductionPlan{}, refundRefusal(refundReductionInvalid)
	}
	plan.replay = true
	return plan, nil
}

func (s RefundReservations) applyReductionPlan(ctx context.Context, tx pgx.Tx, root refundRequest, plan reductionPlan, minor int64, eventID string, at time.Time) error {
	reservations := CreditReservations{Clock: clock.NewFixedClock(at), Actor: paymentcontract.Source}
	if err := releaseReservationDifference(ctx, tx, reservations, plan.parts, plan.total-minor); err != nil {
		return err
	}
	if err := root.reduce(ctx, tx, minor, eventID, at); err != nil {
		return err
	}
	return recordReduction(ctx, tx, root.id, minor, at)
}

func releaseReservationDifference(ctx context.Context, tx pgx.Tx, reservations CreditReservations, parts []refundPart, difference int64) error {
	for _, part := range parts {
		if difference == 0 {
			return nil
		}
		if part.amount <= difference {
			if err := reservations.closeReservation(ctx, tx, part.creditReservation, part.Revision, reservationReleased); err != nil {
				return err
			}
			difference -= part.amount
			continue
		}
		if err := reservations.reduce(ctx, tx, part.creditReservation, part.amount-difference, reservations.Clock.Now()); err != nil {
			return err
		}
		return nil
	}
	return nil
}

func (r refundRequest) reduce(ctx context.Context, tx pgx.Tx, minor int64, eventID string, at time.Time) error {
	previous := r.minor
	if err := r.reduceAmount(ctx, tx, minor); err != nil {
		return err
	}
	return audit.NewWriter(clock.NewFixedClock(at)).WriteLocalHistory(ctx, tx, audit.HistoryRecord{
		Target: r.reference, TargetKind: requestTarget, TargetRevision: r.revision + 1, PreviousRevision: r.revision,
		ChangedFields: []string{amountMinorKey}, Action: refundReductionAction, Actor: paymentcontract.Source,
		Office: r.office, Channel: audit.ChannelService, Outcome: audit.OutcomeSuccess,
		CorrelationReference: eventID, Metadata: map[string]any{amountMinorKey: minor, "previous_amount_minor": previous},
	})
}
