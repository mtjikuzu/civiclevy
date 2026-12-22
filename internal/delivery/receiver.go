package delivery

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Receiver acknowledges one delivered event. Returning nil acknowledges the
// event, including a deduplicated redelivery; any error asks for a retry.
type Receiver interface {
	Receive(ctx context.Context, destination string, event outbox.Event) error
}

// Sender dispatches one committed event to a named destination.
type Sender interface {
	Send(ctx context.Context, destination string, event outbox.Event) error
}

// SenderFunc adapts a function to Sender.
type SenderFunc func(ctx context.Context, destination string, event outbox.Event) error

// Send calls f.
func (f SenderFunc) Send(ctx context.Context, destination string, event outbox.Event) error {
	return f(ctx, destination, event)
}

// ReceiverSender delivers through a Receiver.
type ReceiverSender struct {
	Receiver Receiver
}

// Send calls the receiver for destination.
func (s ReceiverSender) Send(ctx context.Context, destination string, event outbox.Event) error {
	if s.Receiver == nil {
		return fmt.Errorf("delivery receiver unavailable")
	}
	return s.Receiver.Receive(ctx, destination, event)
}

// NewReceiverSender wraps receiver as a Sender.
func NewReceiverSender(receiver Receiver) Sender {
	return ReceiverSender{Receiver: receiver}
}

// ApplyFunc applies one newly seen event inside the receiver's transaction.
// Returning an error rolls back both the change and the dedup record.
type ApplyFunc func(ctx context.Context, tx pgx.Tx, destination string, event outbox.Event) error

// ReceiverOption configures a LocalReceiver.
type ReceiverOption func(*LocalReceiver)

// WithReceiverName sets the fallback receiver identity used when a send has no
// destination.
func WithReceiverName(name string) ReceiverOption {
	return func(r *LocalReceiver) {
		if name != "" {
			r.name = name
		}
	}
}

// WithApply installs the change application callback used for first delivery.
func WithApply(apply ApplyFunc) ReceiverOption {
	return func(r *LocalReceiver) {
		r.apply = apply
	}
}

// LocalReceiver is the database-backed receiver. It deduplicates by event id
// durably and applies the change and dedup record in one transaction.
type LocalReceiver struct {
	store *store.Store
	clock clock.Clock
	name  string
	apply ApplyFunc
}

// NewLocalReceiver builds a receiver backed by store and clock.
func NewLocalReceiver(st *store.Store, c clock.Clock, opts ...ReceiverOption) *LocalReceiver {
	if c == nil {
		c = clock.RealClock{}
	}
	r := &LocalReceiver{store: st, clock: c, name: "local"}
	for _, opt := range opts {
		opt(r)
	}
	return r
}

// Receive applies event once per (receiver, event id). A redelivery of an
// already applied id acknowledges again without applying anything.
func (r *LocalReceiver) Receive(ctx context.Context, destination string, event outbox.Event) error {
	if err := event.ValidatePayload(); err != nil {
		return err
	}
	receiver := destination
	if receiver == "" {
		receiver = r.name
	}
	if r.store == nil {
		return fmt.Errorf("delivery receiver store unavailable")
	}
	if event.ID == "" {
		return fmt.Errorf("delivery receiver event id missing")
	}
	now := r.clock.Now().UTC()
	err := r.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx,
			`INSERT INTO delivery_receiver_dedup
			 (receiver, event_id, subject, event_type, applied_at)
			 VALUES ($1, $2, $3, $4, $5)
			 ON CONFLICT (receiver, event_id) DO NOTHING`,
			receiver, event.ID, event.Subject, event.Type, now,
		)
		if err != nil {
			return fmt.Errorf("record receiver dedup: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return nil
		}
		if r.apply != nil {
			return r.apply(ctx, tx, receiver, event)
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO receiver_applied_change
			 (receiver, event_id, subject, event_type, applied_at)
			 VALUES ($1, $2, $3, $4, $5)`,
			receiver, event.ID, event.Subject, event.Type, now,
		); err != nil {
			return fmt.Errorf("record receiver applied change: %w", err)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("receive event %s: %w", event.ID, err)
	}
	return nil
}
