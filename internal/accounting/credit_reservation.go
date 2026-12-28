package accounting

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	reservationActive   = "active"
	reservationReleased = "released"
	reservationConsumed = "consumed"
	reservationTarget   = "credit_reservation"
	reservationRefusal  = "credit_insufficient"
)

// CreditReservations operates inside the caller's transaction. Return errors
// to WithTx. A refusal is a result so its audit can commit with the reply.
type CreditReservations struct {
	Clock clock.Clock
	Actor domain.PrincipalID
}

// ReservationResult identifies the reservation to release or consume.
type ReservationResult struct {
	ID       int64
	State    string
	Revision int
	Refusal  string
}

type creditReservation struct {
	ReservationResult
	creditID, amount   int64
	purpose, reference string
	refundHeld         bool
}

// Reserve serialises with postings and other reservations on the same account.
// A retry of the same business key never reopens a terminal reservation.
func (s CreditReservations) Reserve(ctx context.Context, tx pgx.Tx, creditID int64, purpose, reference string, minor int64) (ReservationResult, error) {
	if minor <= 0 || strings.TrimSpace(purpose) == "" || strings.TrimSpace(reference) == "" {
		return ReservationResult{}, domain.ErrInvalid
	}
	if err := lockCreditAccount(ctx, tx, creditID); err != nil {
		return ReservationResult{}, err
	}
	r := creditReservation{creditID: creditID, purpose: purpose, reference: reference, amount: minor}
	available, err := r.lookup(ctx, tx)
	if err != nil || r.ID != 0 {
		return r.ReservationResult, err
	}
	switch {
	case purpose == "refund" && r.refundHeld:
		r.Refusal = "refund_hold_active"
	case minor > available:
		r.Refusal = reservationRefusal
	}
	if r.Refusal != "" {
		err = audit.NewWriter(s.Clock).RecordActionFailed(ctx, tx, audit.Event{
			Actor: s.Actor, Channel: audit.ChannelService, Correlation: reference, Purpose: purpose,
			Target: reservationTarget, TargetKind: reservationTarget, Reason: r.Refusal,
		})
		return r.ReservationResult, err
	}
	at := s.Clock.Now()
	if err := r.insert(ctx, tx, at); err != nil {
		return ReservationResult{}, err
	}
	return r.ReservationResult, s.history(ctx, tx, r, "", at)
}

// Release makes an active reservation available without a journal movement.
func (s CreditReservations) Release(ctx context.Context, tx pgx.Tx, id int64, revision int) error {
	return s.finish(ctx, tx, id, revision, reservationReleased, nil)
}

// Consume removes the hold for the supplied posting only. Its debit must
// spend exactly this reservation on the same credit in this transaction.
func (s CreditReservations) Consume(ctx context.Context, tx pgx.Tx, id int64, revision int, post func(context.Context, pgx.Tx) error) error {
	if post == nil {
		return domain.ErrInvalid
	}
	return s.finish(ctx, tx, id, revision, reservationConsumed, post)
}

func (r *creditReservation) transition(revision int, next string) error {
	if r.Revision != revision {
		return domain.NewConflict(domain.ReasonRevisionConflict, "/revision", "Read the current reservation before retrying.")
	}
	if r.State != reservationActive || (next != reservationReleased && next != reservationConsumed) {
		return domain.NewConflict(domain.ReasonInvalidState, "/state", "Only an active reservation can be consumed or released.")
	}
	r.State = next
	r.Revision++
	return nil
}

func (s CreditReservations) finish(ctx context.Context, tx pgx.Tx, id int64, revision int, next string, post func(context.Context, pgx.Tx) error) error {
	r, spent, err := loadReservation(ctx, tx, id)
	if err != nil {
		return err
	}
	if err := s.closeReservation(ctx, tx, r, revision, next); err != nil || post == nil {
		return err
	}
	if err := post(ctx, tx); err != nil {
		return err
	}
	return r.checkSpend(ctx, tx, spent)
}

// A multi-credit journal closes each part before posting and verifies
// all debits together, while still holding the account locks.
func (s CreditReservations) closeReservation(ctx context.Context, tx pgx.Tx, r creditReservation, revision int, next string) error {
	if err := r.transition(revision, next); err != nil {
		return err
	}
	at := s.Clock.Now()
	if err := r.end(ctx, tx, at); err != nil {
		return err
	}
	return s.history(ctx, tx, r, reservationActive, at)
}

// reduce lowers an active reservation to next and releases the difference.
func (s CreditReservations) reduce(ctx context.Context, tx pgx.Tx, r creditReservation, next int64, at time.Time) error {
	if next <= 0 || next >= r.amount {
		return domain.ErrInvalid
	}
	previous := r.amount
	if err := r.reduceAmount(ctx, tx, next); err != nil {
		return err
	}
	r.amount = next
	return audit.NewWriter(clock.NewFixedClock(at)).WriteLocalHistory(ctx, tx, audit.HistoryRecord{
		Target: fmt.Sprintf("CRR-%d", r.ID), TargetKind: reservationTarget, TargetRevision: r.Revision,
		Action: reservationTarget + "_reduced", Actor: s.Actor, Channel: audit.ChannelService, Outcome: audit.OutcomeSuccess,
		PreviousState: reservationActive, NextState: reservationActive, ChangedFields: []string{amountMinorKey},
		Purpose: r.purpose, CorrelationReference: r.reference,
		Metadata: map[string]any{"credit_id": r.creditID, amountMinorKey: next, "previous_amount_minor": previous},
	})
}

func (s CreditReservations) history(ctx context.Context, tx pgx.Tx, r creditReservation, previous string, at time.Time) error {
	return audit.NewWriter(clock.NewFixedClock(at)).WriteLocalHistory(ctx, tx, audit.HistoryRecord{
		Target: fmt.Sprintf("CRR-%d", r.ID), TargetKind: reservationTarget, TargetRevision: r.Revision,
		Action: reservationTarget + "_" + r.State, Actor: s.Actor, Channel: audit.ChannelService, Outcome: audit.OutcomeSuccess,
		PreviousState: previous, NextState: r.State, Purpose: r.purpose, CorrelationReference: r.reference,
		Metadata: map[string]any{"credit_id": r.creditID, amountMinorKey: r.amount},
	})
}
