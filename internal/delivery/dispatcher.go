// Package delivery delivers committed outbox events to destinations in order,
// at least once, with durable retries, leases and receiver deduplication.
package delivery

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Option configures a Dispatcher.
type Option func(*Dispatcher)

// WithLogger sets the dispatcher logger.
func WithLogger(logger *slog.Logger) Option {
	return func(d *Dispatcher) {
		if logger != nil {
			d.logger = logger
		}
	}
}

// Outcome reports the result of one dispatched event.
type Outcome struct {
	Destination   string     `json:"destination"`
	EventID       string     `json:"event_id"`
	Subject       string     `json:"subject"`
	Attempt       int        `json:"attempt"`
	Outcome       string     `json:"outcome"`
	NextAttemptAt *time.Time `json:"next_attempt_at,omitempty"`
	Error         string     `json:"error,omitempty"`
}

// Result summarizes one DispatchDue pass.
type Result struct {
	Acknowledged int       `json:"acknowledged"`
	Failed       int       `json:"failed"`
	DeadLettered int       `json:"dead_lettered"`
	Deliveries   []Outcome `json:"deliveries,omitempty"`
}

// Dispatcher claims durable deliveries with leases, sends them, and records
// acknowledgements, retry deadlines or dead letters.
type Dispatcher struct {
	store        *store.Store
	clock        clock.Clock
	cfg          Config
	senders      map[string]Sender
	destinations []string
	logger       *slog.Logger
	owner        string
}

// NewDispatcher builds a dispatcher for the named destination senders.
func NewDispatcher(st *store.Store, c clock.Clock, cfg Config, senders map[string]Sender, opts ...Option) *Dispatcher {
	if c == nil {
		c = clock.RealClock{}
	}
	d := &Dispatcher{
		store:   st,
		clock:   c,
		cfg:     cfg.normalized(),
		senders: maps.Clone(senders),
		logger:  slog.New(slog.DiscardHandler),
		owner:   rand.Text(),
	}
	d.destinations = slices.Sorted(maps.Keys(d.senders))
	for _, opt := range opts {
		opt(d)
	}
	return d
}

// DispatchDue delivers every currently eligible head event for every
// destination, draining each order key in committed order until nothing is
// due. Sender failures are recorded on the delivery, not returned as fatal.
func (d *Dispatcher) DispatchDue(ctx context.Context) (Result, error) {
	result := Result{}
	if d.store == nil {
		return result, fmt.Errorf("delivery store unavailable")
	}
	if len(d.destinations) == 0 {
		return result, nil
	}
	if err := d.materialize(ctx, d.clock.Now().UTC()); err != nil {
		return result, err
	}
	for {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		claimed, err := d.claimReady(ctx)
		if err != nil {
			return result, err
		}
		if len(claimed) == 0 {
			return result, nil
		}
		for i := range claimed {
			if err := d.deliver(ctx, claimed[i], &result); err != nil {
				return result, err
			}
		}
	}
}

func (d *Dispatcher) deliver(ctx context.Context, c claimedEvent, result *Result) error {
	sender := d.senders[c.destination]
	var sendErr error
	if sender == nil {
		sendErr = fmt.Errorf("sender unavailable for destination %s", c.destination)
	} else {
		sendErr = sender.Send(ctx, c.destination, c.event)
	}
	if sendErr == nil {
		if err := d.acknowledge(ctx, c); err != nil {
			if errors.Is(err, ErrLeaseLost) {
				d.logger.WarnContext(ctx, "event delivery acknowledgement lease lost",
					slog.String("destination", c.destination),
					slog.String("event_id", c.eventID))
				return nil
			}
			return err
		}
		result.Acknowledged++
		result.Deliveries = append(result.Deliveries, Outcome{
			Destination: c.destination, EventID: c.eventID, Subject: c.subject,
			Attempt: c.attempt, Outcome: OutcomeAcknowledged,
		})
		return nil
	}
	errMsg := sendErr.Error()
	outcome, next, err := d.fail(ctx, c, errMsg)
	if err != nil {
		if errors.Is(err, ErrLeaseLost) {
			d.logger.WarnContext(ctx, "event delivery failure lease lost",
				slog.String("destination", c.destination),
				slog.String("event_id", c.eventID))
			return nil
		}
		return err
	}
	if outcome == OutcomeDeadLettered {
		result.DeadLettered++
	} else {
		result.Failed++
	}
	result.Deliveries = append(result.Deliveries, Outcome{
		Destination: c.destination, EventID: c.eventID, Subject: c.subject,
		Attempt: c.attempt, Outcome: outcome, NextAttemptAt: next, Error: errMsg,
	})
	d.logger.WarnContext(ctx, "event delivery attempt failed",
		slog.String("destination", c.destination),
		slog.String("event_id", c.eventID),
		slog.Int("attempt", c.attempt),
		slog.String("outcome", outcome))
	return nil
}

// Run dispatches due events immediately and then at the configured poll
// interval until ctx is cancelled.
func (d *Dispatcher) Run(ctx context.Context) {
	d.dispatchAndLog(ctx)
	timer := time.NewTimer(d.cfg.PollInterval)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			d.dispatchAndLog(ctx)
			timer.Reset(d.cfg.PollInterval)
		}
	}
}

func (d *Dispatcher) dispatchAndLog(ctx context.Context) {
	if _, err := d.DispatchDue(ctx); err != nil && ctx.Err() == nil {
		d.logger.ErrorContext(ctx, "event delivery pass failed", slog.Any("error", err))
	}
}

func randToken() string {
	return rand.Text()
}
