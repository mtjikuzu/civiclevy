package delivery

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const recoveryAction = "delivery_requeued"

// RequeueDeadLetter is the trusted dispatcher operation for local jobs. HTTP
// operators must instead identify a specific failure, even after re-exhaustion.
func (d *Dispatcher) RequeueDeadLetter(ctx context.Context, destination, eventID string) (bool, error) {
	if d.store == nil {
		return false, fmt.Errorf("delivery store unavailable")
	}
	event := audit.Event{Actor: "dispatcher", Office: "system", Channel: audit.ChannelService, Purpose: recoveryAction, Correlation: eventID}
	found := false
	err := d.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		l, err := lockLetter(ctx, tx, recoveryKey{destination: destination, eventID: eventID}, "")
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		found = true
		return d.requeue(ctx, tx, l, event)
	})
	return found && err == nil, err
}

func (d *Dispatcher) recoverLetter(ctx context.Context, p auth.Principal, requestID string, id int64) error {
	event := accessEvent(p, requestID, recoveryAction)
	var refused error
	err := d.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		deny := func(reason string, err error) error {
			refused = err
			event.Reason = reason
			return audit.NewWriter(d.clock).RecordActionFailed(ctx, tx, event)
		}
		if !p.HasRole(auth.RoleSupervisor) || p.Office == "" || !p.OfficeAssigned() {
			return deny("recovery_denied", domain.ErrForbidden)
		}
		if id <= 0 {
			return deny("invalid_letter", domain.ErrInvalid)
		}
		l, err := lockLetter(ctx, tx, recoveryKey{id: id}, event.Office)
		if errors.Is(err, pgx.ErrNoRows) {
			return deny("unresolved_letter_not_found", domain.ErrNotFound)
		}
		if err != nil {
			return err
		}
		return d.requeue(ctx, tx, l, event)
	})
	if err != nil {
		return err
	}
	return refused
}

func (d *Dispatcher) requeue(ctx context.Context, tx pgx.Tx, l DeadLetter, event audit.Event) error {
	if err := resolveLetter(ctx, tx, l, d.clock.Now().UTC()); err != nil {
		return err
	}
	// This is a delivery operation, not another application lifecycle event.
	return audit.NewWriter(d.clock).WriteHistory(ctx, tx, audit.HistoryRecord{
		Target: l.Subject, TargetKind: deliveryKind, TargetRevision: l.Revision, Action: recoveryAction,
		Actor: event.Actor, Office: event.Office, Channel: event.Channel, CorrelationReference: event.Correlation,
		Outcome: audit.OutcomeSuccess, Purpose: event.Purpose, ChangedFields: []string{"state", "next_attempt_at"},
		Metadata: map[string]any{"dead_letter_id": l.ID, "event_id": l.EventID, "destination": l.Destination,
			"sequence": l.Sequence, "previous_state": StateDeadLettered, "next_state": StatePending},
	})
}
