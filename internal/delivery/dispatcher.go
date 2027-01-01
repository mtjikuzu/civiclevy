// Package delivery delivers committed outbox events to destinations in order,
// at least once, with durable retries, leases and receiver deduplication.
package delivery

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"sync"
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
	store             *store.Store
	clock             clock.Clock
	cfg               Config
	registry          *Registry
	logger            *slog.Logger
	owner             string
	sources           []sourceBinding
	sourceErr         error
	sourcesConfigured bool
}

// WithSource registers one outbox source on the dispatcher. Calling it
// replaces the built-in registry source default; pass RegistrySource too to
// keep the registry outbox registered alongside another source.
func WithSource(source Source) Option {
	return func(d *Dispatcher) {
		d.sourcesConfigured = true
		d.addSource(source)
	}
}

func (d *Dispatcher) addSource(source Source) {
	binding, err := bindSource(source)
	if err != nil {
		d.recordSourceError(err)
		return
	}
	for i := range d.sources {
		if d.sources[i].spec.Name == binding.spec.Name {
			d.recordSourceError(fmt.Errorf("source %q already registered", binding.spec.Name))
			return
		}
	}
	if binding.store == nil {
		binding.store = d.store
	}
	d.sources = append(d.sources, binding)
}

func (d *Dispatcher) recordSourceError(err error) {
	if d.sourceErr == nil {
		d.sourceErr = err
	}
}

// NewDispatcher builds a dispatcher for registry. The registry is the single
// source of destination subscriptions, grants and senders; destinations not
// explicitly registered never receive events. Without WithSource it reads the
// built-in registry outbox source.
func NewDispatcher(st *store.Store, c clock.Clock, cfg Config, registry *Registry, opts ...Option) *Dispatcher {
	if c == nil {
		c = clock.RealClock{}
	}
	if registry == nil {
		registry = NewRegistry()
	}
	d := &Dispatcher{
		store:    st,
		clock:    c,
		cfg:      cfg.normalized(),
		registry: registry,
		logger:   slog.New(slog.DiscardHandler),
		owner:    rand.Text(),
	}
	for _, opt := range opts {
		opt(d)
	}
	if !d.sourcesConfigured {
		WithSource(RegistrySource())(d)
	}
	return d
}

// DispatchDue materializes deliveries only for subscribed destinations and
// drains each destination independently. A failing or slow destination never
// blocks or reorders another destination's stream. Sender failures are
// recorded on the delivery, not returned as fatal.
func (d *Dispatcher) DispatchDue(ctx context.Context) (Result, error) {
	if d.store == nil {
		return Result{}, fmt.Errorf("delivery store unavailable")
	}
	if d.sourceErr != nil {
		return Result{}, d.sourceErr
	}
	destinations := d.registry.Names()
	if len(destinations) == 0 {
		return Result{}, nil
	}
	now := d.clock.Now().UTC()
	return dispatchAll(len(d.sources), func(i int) (Result, error) {
		// Each poll owns just one outbox. A blocked validation, failed
		// transaction or bad route cannot strand another outbox's leases.
		result, err := d.dispatchSource(ctx, &d.sources[i], now, destinations)
		if err != nil {
			return result, fmt.Errorf("poll source %q: %w", d.sources[i].name(), err)
		}
		return result, nil
	})
}

func (d *Dispatcher) dispatchSource(ctx context.Context, source *sourceBinding, now time.Time, destinations []string) (Result, error) {
	ready, err := d.prepareSource(ctx, source, now, destinations)
	if err != nil {
		return Result{}, err
	}
	return dispatchAll(len(ready), func(i int) (Result, error) {
		return d.dispatchDestination(ctx, source, ready[i])
	})
}

func dispatchAll(count int, run func(int) (Result, error)) (Result, error) {
	results := make([]Result, count)
	errs := make([]error, count)
	var wg sync.WaitGroup
	for i := range count {
		wg.Go(func() { results[i], errs[i] = run(i) })
	}
	wg.Wait()
	var total Result
	for _, r := range results {
		total.Acknowledged += r.Acknowledged
		total.Failed += r.Failed
		total.DeadLettered += r.DeadLettered
		total.Deliveries = append(total.Deliveries, r.Deliveries...)
	}
	return total, errors.Join(errs...)
}

func (d *Dispatcher) dispatchDestination(ctx context.Context, source *sourceBinding, destination string) (Result, error) {
	var result Result
	var failures []error
	for {
		if err := ctx.Err(); err != nil {
			return result, errors.Join(append(failures, err)...)
		}
		claimed, err := d.claimReadyFor(ctx, source, []string{destination})
		if err != nil || len(claimed) == 0 {
			return result, errors.Join(append(failures, err)...)
		}
		for i := range claimed {
			if err := claimed[i].decodeError; err != nil {
				failures = append(failures, err)
			}
			if err := d.deliver(ctx, claimed[i], &result); err != nil {
				return result, errors.Join(append(failures, err)...)
			}
		}
	}
}

func (d *Dispatcher) deliver(ctx context.Context, c claimedEvent, result *Result) error {
	destination, registered := d.registry.Destination(c.destination)
	var sendErr error
	meta := c.meta()
	switch {
	case c.payloadError != nil:
		sendErr = c.payloadError
	case !registered:
		sendErr = fmt.Errorf("sender unavailable for destination %s", c.destination)
	case !d.registry.subscribed(c.destination, meta):
		sendErr = fmt.Errorf("destination %s is not subscribed to event %s", c.destination, c.eventID)
	case destination.Sender == nil && destination.EventSender == nil:
		sendErr = fmt.Errorf("sender unavailable for destination %s", c.destination)
	default:
		sendErr = sendFiltered(ctx, destination, c)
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
	outcome, next, err := d.fail(ctx, c, sendErr)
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

func sendFiltered(ctx context.Context, destination Destination, c claimedEvent) error {
	if c.message.legacy != nil && destination.Sender != nil {
		filtered, err := filterEvent(destination.Grant, *c.message.legacy)
		if err != nil {
			return fmt.Errorf("filter event %s for destination %s: %w", c.eventID, c.destination, err)
		}
		return destination.Sender.Send(ctx, c.destination, filtered)
	}
	if destination.EventSender != nil {
		filtered, err := filterDeliveryEvent(destination.Grant, c.message)
		if err != nil {
			return fmt.Errorf("filter event %s for destination %s: %w", c.eventID, c.destination, err)
		}
		return destination.EventSender.SendEvent(ctx, c.destination, filtered)
	}
	if c.message.legacy == nil {
		return fmt.Errorf("sender for destination %s does not accept source %s events", c.destination, c.source.name())
	}
	return fmt.Errorf("sender unavailable for destination %s", c.destination)
}

// Run dispatches due events immediately and then at the configured poll
// interval until ctx is cancelled.
func (d *Dispatcher) Run(ctx context.Context, afterPoll ...func(context.Context) error) {
	d.RunObserved(ctx, nil, afterPoll...)
}

// RunObserved runs the same loop as Run and reports each completed poll,
// including sender outcomes and any hook errors, on the loop goroutine.
func (d *Dispatcher) RunObserved(ctx context.Context, observe func(Result, error), afterPoll ...func(context.Context) error) {
	poll := func() {
		result, err := d.dispatchAndLog(ctx, afterPoll...)
		if observe != nil {
			observe(result, err)
		}
	}
	poll()
	timer := time.NewTimer(d.cfg.PollInterval)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			poll()
			timer.Reset(d.cfg.PollInterval)
		}
	}
}

func (d *Dispatcher) dispatchAndLog(ctx context.Context, afterPoll ...func(context.Context) error) (Result, error) {
	result, passErr := d.DispatchDue(ctx)
	if passErr != nil && ctx.Err() == nil {
		d.logger.ErrorContext(ctx, "event delivery pass failed", slog.Any("error", passErr))
	}
	for _, run := range afterPoll {
		if err := run(ctx); err != nil {
			passErr = errors.Join(passErr, err)
			if ctx.Err() == nil {
				d.logger.ErrorContext(ctx, "post-delivery pass failed", slog.Any("error", err))
			}
		}
	}
	return result, passErr
}

func randToken() string {
	return rand.Text()
}
