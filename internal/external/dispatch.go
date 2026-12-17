// Package external gates outbound exchanges to local receivers.
package external

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Request carries the actual outbound fields, not a separate declaration of them.
// Correlation is an opaque reference; actor and office are local audit context.
type Request struct {
	Actor                          domain.PrincipalID
	Office, Correlation            string
	Instrument, Recipient, Purpose string
	Fields                         map[string]string
}

// Receiver accepts only the correlation reference and authorised business fields.
type Receiver interface {
	Receive(ctx context.Context, correlation string, fields map[string]string) error
}

// Denied is a sharing refusal, not a transient receiver failure.
type Denied struct{ Reason string }

func (e *Denied) Error() string { return "sharing withheld: " + e.Reason }

// Dispatcher binds trusted recipient codes to their local ports.
type Dispatcher struct {
	store     *store.Store
	clock     clock.Clock
	current   func() *countrypack.Pack
	receivers map[string]Receiver
}

// NewDispatcher takes a source of current, immutable local pack snapshots.
// No grant or receiver selection is accepted from a queued decision.
func NewDispatcher(s *store.Store, c clock.Clock, current func() *countrypack.Pack, receivers map[string]Receiver) *Dispatcher {
	return &Dispatcher{store: s, clock: c, current: current, receivers: maps.Clone(receivers)}
}

// Dispatch commits the sharing decision before releasing any fields. Allowed
// describes authorisation, not a delivery acknowledgement.
func (d *Dispatcher) Dispatch(ctx context.Context, r Request) error {
	r.Fields = maps.Clone(r.Fields)
	fields := slices.Sorted(maps.Keys(r.Fields))
	pack := d.current()
	at := d.clock.Now().UTC()
	grant, reason := resolve(pack, at, r, fields)
	h := audit.HistoryRecord{
		Target: "exchange:" + r.Recipient, Action: "exchange_dispatch", Actor: r.Actor, Office: r.Office,
		Channel: "service", CorrelationReference: r.Correlation, Purpose: r.Purpose,
		ChangedFields: fields, Reason: reason, Outcome: "withheld", BasisReference: r.Instrument,
	}
	if grant != nil {
		// Instrument is the unique grant key within a validated edition.
		h.Outcome = "allowed"
		h.BasisReference = pack.Edition + "/" + grant.Instrument
	}
	// Use the pool, never a caller's transaction: returning Denied must not
	// roll back this append. The decision and its record use the same instant.
	if err := audit.NewWriter(clock.NewFixedClock(at)).WriteHistory(ctx, d.store, h); err != nil {
		return err
	}
	if grant == nil {
		return &Denied{Reason: reason}
	}
	receiver := d.receivers[grant.Recipient]
	if receiver == nil {
		return errors.New("exchange receiver unavailable")
	}
	return receiver.Receive(ctx, r.Correlation, r.Fields)
}

func resolve(p *countrypack.Pack, at time.Time, r Request, fields []string) (*countrypack.Grant, string) {
	if p == nil || r.Instrument == "" {
		return nil, "unknown_instrument"
	}
	var selected *countrypack.Grant
	current := 0
	for i := range p.Grants {
		g := &p.Grants[i]
		if g.Instrument == r.Instrument {
			selected = g
		}
		if g.Recipient == r.Recipient && g.Purpose == r.Purpose && validity(g, at) == "" {
			current++
		}
	}
	switch {
	case selected == nil:
		return nil, "unknown_instrument"
	case selected.Recipient != r.Recipient:
		return nil, "recipient_mismatch"
	case selected.Purpose != r.Purpose:
		return nil, "purpose_mismatch"
	case current > 1:
		return nil, "ambiguous"
	}
	if reason := validity(selected, at); reason != "" {
		return nil, reason
	}
	for _, field := range fields {
		if !slices.Contains(selected.Fields, field) {
			return nil, "field_not_permitted"
		}
	}
	return selected, ""
}

func validity(g *countrypack.Grant, at time.Time) string {
	if !g.Enabled {
		return "disabled"
	}
	from, errFrom := time.Parse(time.DateOnly, g.ValidFrom)
	until, errUntil := time.Parse(time.DateOnly, g.ValidUntil)
	switch {
	case errFrom != nil || errUntil != nil || !from.Before(until):
		return "invalid_dates"
	case at.Before(from):
		return "not_yet_valid"
	case !at.Before(until):
		return "expired"
	default:
		return ""
	}
}
