package wiring

import (
	"context"
	"errors"
	"fmt"

	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// OpenFilingStore opens a store on url whose connections switch to Filing's
// runtime role and set search_path to filing, exactly as the registry store
// does for its schema. Callers apply registry migrations before Filing's.
func OpenFilingStore(ctx context.Context, url string, opts ...store.Option) (*store.Store, error) {
	options := []store.Option{
		store.WithSchema(filing.Schema),
		store.WithRuntimeRole(filing.RuntimeRole),
		store.WithVersionTable(filing.VersionTable),
		store.WithMigrations(filing.Migrations()),
		store.WithFilingSchemaBootstrap(),
	}
	options = append(options, opts...)
	return store.New(ctx, url, options...)
}

// filingOutboxSource describes the Filing outbox to the shared delivery
// dispatcher. Filing's own store is supplied because each module runtime role
// may read only its own schema.
func filingOutboxSource(st *store.Store) delivery.Source {
	return delivery.Source{
		Name:              filing.SourceName,
		CloudEventsSource: filing.Source,
		Store:             st,
		Tables: delivery.TableNames{
			Outbox:      "filing.outbox",
			Deliveries:  "filing.event_delivery",
			Attempts:    "filing.event_delivery_attempt",
			DeadLetters: "filing.event_dead_letter",
		},
		Decode: decodeFilingEnvelope,
	}
}

func decodeFilingEnvelope(raw []byte) (delivery.Event, error) {
	event, err := filing.DecodeEvent(raw)
	if err != nil {
		return delivery.Event{}, err
	}
	return delivery.Event{
		SpecVersion:  event.SpecVersion,
		ID:           event.ID,
		Source:       event.Source,
		Type:         event.Type,
		Subject:      event.Subject,
		Time:         event.Time,
		Sequence:     event.Sequence,
		Data:         event.Data,
		Revision:     event.Revision,
		Action:       event.Action(),
		PayloadError: event.ValidatePayload(),
	}, nil
}

// Stores pairs the module stores the service opens on one database.
type Stores struct {
	Registry    *store.Store
	Filing      *store.Store
	Accounting  *store.Store
	Enforcement *store.Store
}

// Ready checks the module stores and reports each schema version mismatch
// with the module it belongs to.
func (s *Stores) Ready(ctx context.Context) error {
	var errs []error
	if s == nil || s.Registry == nil {
		errs = append(errs, errors.New("registry store is not configured"))
	} else if err := s.Registry.Ready(ctx); err != nil {
		errs = append(errs, fmt.Errorf("registry: %w", err))
	}
	if s == nil || s.Filing == nil {
		errs = append(errs, errors.New("filing store is not configured"))
	} else if err := s.Filing.Ready(ctx); err != nil {
		errs = append(errs, fmt.Errorf("filing: %w", err))
	}
	if s != nil && s.Accounting != nil {
		if err := s.Accounting.Ready(ctx); err != nil {
			errs = append(errs, fmt.Errorf("accounting: %w", err))
		}
	}
	if s != nil && s.Enforcement != nil {
		if err := s.Enforcement.Ready(ctx); err != nil {
			errs = append(errs, fmt.Errorf("enforcement: %w", err))
		}
	}
	return errors.Join(errs...)
}

// Close releases the module stores.
func (s *Stores) Close() {
	if s == nil {
		return
	}
	if s.Registry != nil {
		s.Registry.Close()
	}
	if s.Filing != nil {
		s.Filing.Close()
	}
	if s.Accounting != nil {
		s.Accounting.Close()
	}
	if s.Enforcement != nil {
		s.Enforcement.Close()
	}
}
