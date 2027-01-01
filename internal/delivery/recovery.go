package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const recoveryAction = "delivery_requeued"

type letterHandle struct {
	source string
	id     int64
}

func (l *LetterView) setHandle(source string) {
	l.Handle = strconv.FormatInt(l.ID, 10)
	if source != registrySourceName {
		l.Handle = source + ":" + l.Handle
		l.ID = 0
	}
}

func parseLetterHandle(raw string) letterHandle {
	source, number, qualified := strings.Cut(raw, ":")
	if !qualified {
		source, number = registrySourceName, raw
	}
	id, err := strconv.ParseInt(number, 10, 64)
	if err != nil || id <= 0 || !sourceName.MatchString(source) || strconv.FormatInt(id, 10) != number {
		return letterHandle{}
	}
	return letterHandle{source, id}
}

func (d *Dispatcher) sourceNamed(name string) *sourceBinding {
	for i := range d.sources {
		if d.sources[i].name() == name {
			return &d.sources[i]
		}
	}
	return nil
}

// RequeueDeadLetter is the trusted dispatcher operation for local jobs. HTTP
// operators must instead identify a specific failure, even after re-exhaustion.
func (d *Dispatcher) RequeueDeadLetter(ctx context.Context, destination, eventID string) (bool, error) {
	if d.store == nil {
		return false, fmt.Errorf("delivery store unavailable")
	}
	if d.sourceErr != nil {
		return false, d.sourceErr
	}
	handle, err := d.unresolvedHandle(ctx, destination, eventID)
	if err != nil || handle.id == 0 {
		return false, err
	}
	event := audit.Event{Actor: "dispatcher", Office: "system", Channel: audit.ChannelService, Purpose: recoveryAction, Correlation: eventID}
	source := d.sourceNamed(handle.source)
	found := false
	err = source.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		l, err := lockLetter(ctx, tx, source, handle.id)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		found = true
		return d.requeue(ctx, tx, source, l, event)
	})
	return found && err == nil, err
}

func (d *Dispatcher) recoverLetter(ctx context.Context, p auth.Principal, requestID string, handle letterHandle) error {
	if d.sourceErr != nil {
		return d.sourceErr
	}
	// A concurrent recovery or audit append can advance a row in the
	// snapshot. Only restart a transaction PostgreSQL has rolled back,
	// including the office decision and exact-letter lock.
	for attempt := 1; ; attempt++ {
		err := d.recoverAtSnapshot(ctx, p, requestID, handle)
		var pgErr *pgconn.PgError
		if attempt >= 3 || !errors.As(err, &pgErr) || pgErr.Code != "40001" {
			return err
		}
	}
}

func (d *Dispatcher) recoverAtSnapshot(ctx context.Context, p auth.Principal, requestID string, handle letterHandle) error {
	event := accessEvent(p, requestID, recoveryAction)
	source := d.sourceNamed(handle.source)
	var refused error
	err := d.withRecoverySnapshot(ctx, source, func(tx, registry pgx.Tx) error {
		deny := func(reason string, err error) error {
			refused = err
			event.Reason = reason
			return audit.NewWriter(d.clock).RecordActionFailed(ctx, tx, event)
		}
		if !p.HasRole(auth.RoleSupervisor) || p.Office == "" || !p.OfficeAssigned() {
			return deny("recovery_denied", domain.ErrForbidden)
		}
		if handle.id <= 0 {
			return deny("invalid_letter", domain.ErrInvalid)
		}
		l, err := operatorLetter(ctx, tx, registry, source, handle.id, event.Office)
		if errors.Is(err, pgx.ErrNoRows) {
			return deny("unresolved_letter_not_found", domain.ErrNotFound)
		}
		if err != nil {
			return err
		}
		return d.requeue(ctx, tx, source, l, event)
	})
	if err != nil {
		return err
	}
	return refused
}

func operatorLetter(ctx context.Context, tx, registry pgx.Tx, source *sourceBinding, id int64, office string) (DeadLetter, error) {
	if source == nil {
		return DeadLetter{}, pgx.ErrNoRows
	}
	l, err := lockLetter(ctx, tx, source, id)
	if err != nil {
		return DeadLetter{}, err
	}
	allowed, err := source.visibleEvents(ctx, tx, registry, ScopeFilter{Office: office, EventID: l.EventID})
	if err != nil {
		return DeadLetter{}, err
	}
	if !slices.Contains(allowed, l.EventID) {
		return DeadLetter{}, pgx.ErrNoRows
	}
	return l, nil
}

func (d *Dispatcher) requeue(ctx context.Context, tx pgx.Tx, source *sourceBinding, l DeadLetter, event audit.Event) error {
	if err := resolveLetter(ctx, tx, source, l, d.clock.Now().UTC()); err != nil {
		return err
	}
	// This is a delivery operation, not another application lifecycle event.
	return audit.NewWriter(d.clock).WriteHistory(ctx, tx, audit.HistoryRecord{
		Target: l.Subject, TargetKind: deliveryKind, TargetRevision: l.Revision, Action: recoveryAction,
		Actor: event.Actor, Office: event.Office, Channel: event.Channel, CorrelationReference: event.Correlation,
		Outcome: audit.OutcomeSuccess, Purpose: event.Purpose, ChangedFields: []string{"state", "next_attempt_at"},
		Metadata: map[string]any{"source": source.name(), "dead_letter_id": l.ID, "event_id": l.EventID, "destination": l.Destination,
			"sequence": l.Sequence, "previous_state": StateDeadLettered, "next_state": StatePending},
	})
}
