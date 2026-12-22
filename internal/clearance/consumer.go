package clearance

import (
	"context"
	"fmt"
	"maps"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// TaskApplyFunc applies one newly seen clearance task inside the consumer's
// receiver transaction. Returning an error rolls back both the effect and the
// durable dedup record so the delivery can be retried with the same key.
type TaskApplyFunc func(ctx context.Context, tx pgx.Tx, task outbox.TaskEvent) error

type taskConsumerConfig struct {
	apply TaskApplyFunc
}

// TaskConsumerOption configures a TaskConsumer.
type TaskConsumerOption func(*taskConsumerConfig)

// WithTaskApply installs the change application callback for first delivery of
// a task to a consumer.
func WithTaskApply(apply TaskApplyFunc) TaskConsumerOption {
	return func(c *taskConsumerConfig) {
		c.apply = apply
	}
}

// TaskConsumer is one local in-process consumer behind delivery.Receiver. It
// deduplicates by the receiver destination and the stable event id derived from
// the task idempotency key, so a redelivery acknowledges without reapplying.
type TaskConsumer struct {
	destination string
	receiver    *delivery.LocalReceiver
}

// NewTaskConsumer builds a local consumer for one closed-set task destination.
func NewTaskConsumer(st *store.Store, c clock.Clock, destination string,
	opts ...TaskConsumerOption) (*TaskConsumer, error) {
	if !outbox.IsTaskDestination(destination) {
		return nil, fmt.Errorf("unknown task destination %q", destination)
	}
	cfg := taskConsumerConfig{}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	receiverOpts := []delivery.ReceiverOption{delivery.WithReceiverName(destination)}
	if cfg.apply != nil {
		apply := cfg.apply
		receiverOpts = append(receiverOpts, delivery.WithApply(
			func(ctx context.Context, tx pgx.Tx, _ string, event outbox.Event) error {
				task, err := outbox.ReadTaskEvent(event)
				if err != nil {
					return err
				}
				return apply(ctx, tx, task)
			}))
	}
	return &TaskConsumer{
		destination: destination,
		receiver:    delivery.NewLocalReceiver(st, c, receiverOpts...),
	}, nil
}

// Destination returns the task destination this consumer serves.
func (c *TaskConsumer) Destination() string {
	return c.destination
}

// Receive validates the versioned task event and applies it at most once for
// this consumer's destination.
func (c *TaskConsumer) Receive(ctx context.Context, destination string, event outbox.Event) error {
	task, err := outbox.ReadTaskEvent(event)
	if err != nil {
		return err
	}
	if destination != "" && destination != c.destination {
		return fmt.Errorf("task consumer %q received delivery for destination %q",
			c.destination, destination)
	}
	if task.Destination != c.destination {
		return fmt.Errorf("task consumer %q rejected task destination %q",
			c.destination, task.Destination)
	}
	// A legacy copy may have a different transport ID for the same task.
	event.ID = outbox.TaskEventID(task.IdempotencyKey)
	return c.receiver.Receive(ctx, c.destination, event)
}

// TaskRouter routes each versioned task event by its destination to exactly one
// local consumer. The destination set is closed: an unknown or missing
// destination is an error, never a silent drop.
type TaskRouter struct {
	consumers map[string]delivery.Receiver
}

// NewTaskRouter builds a router that requires exactly one consumer for every
// closed-set task destination and rejects unknown destinations.
func NewTaskRouter(consumers map[string]delivery.Receiver) (*TaskRouter, error) {
	cloned := maps.Clone(consumers)
	if cloned == nil {
		cloned = map[string]delivery.Receiver{}
	}
	for _, destination := range outbox.TaskDestinationNames() {
		if cloned[destination] == nil {
			return nil, fmt.Errorf("missing task consumer for destination %q", destination)
		}
	}
	for destination := range cloned {
		if !outbox.IsTaskDestination(destination) {
			return nil, fmt.Errorf("unknown task destination %q", destination)
		}
	}
	return &TaskRouter{consumers: cloned}, nil
}

// NewLocalTaskRouter builds a router with local database-backed consumers for
// every closed-set task destination.
func NewLocalTaskRouter(st *store.Store, c clock.Clock) (*TaskRouter, error) {
	consumers := make(map[string]delivery.Receiver, len(outbox.TaskDestinationNames()))
	for _, destination := range outbox.TaskDestinationNames() {
		consumer, err := NewTaskConsumer(st, c, destination)
		if err != nil {
			return nil, err
		}
		consumers[destination] = consumer
	}
	return NewTaskRouter(consumers)
}

// Route reads the task event destination and dispatches it to exactly one
// local consumer.
func (r *TaskRouter) Route(ctx context.Context, event outbox.Event) error {
	task, err := outbox.ReadTaskEvent(event)
	if err != nil {
		return err
	}
	consumer := r.consumers[task.Destination]
	if consumer == nil {
		return fmt.Errorf("no task consumer for destination %q", task.Destination)
	}
	return consumer.Receive(ctx, task.Destination, event)
}

// Receive routes event by its task destination, ignoring the transport
// destination.
func (r *TaskRouter) Receive(ctx context.Context, _ string, event outbox.Event) error {
	return r.Route(ctx, event)
}

// Send routes event by its task destination so the router can be used as a
// delivery.Sender for destination-targeted task events.
func (r *TaskRouter) Send(ctx context.Context, _ string, event outbox.Event) error {
	return r.Route(ctx, event)
}
