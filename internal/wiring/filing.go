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
		OfficeScope:       currentOfficeScope(filing.DeliverySubjects),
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
	Payments    *store.Store
	Audit       *store.Store

	// accountingMode is the resolved mode readiness reports.
	accountingMode AccountingMode
}

// Ready checks the module stores and reports each schema version mismatch
// with the module it belongs to.
func (s *Stores) Ready(ctx context.Context) error {
	var errs []error
	if s == nil {
		s = &Stores{}
	}
	for _, module := range []struct {
		name     string
		db       *store.Store
		required bool
	}{
		{"registry", s.Registry, true},
		{"filing", s.Filing, true},
		{"accounting", s.Accounting, false},
		{"enforcement", s.Enforcement, false},
		{"payments", s.Payments, false},
		{"audit", s.Audit, false},
	} {
		if module.db == nil {
			if module.required {
				errs = append(errs, fmt.Errorf("%s store is not configured", module.name))
			}
			continue
		}
		if err := module.db.Ready(ctx); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", module.name, err))
		}
	}
	return errors.Join(errs...)
}

// Close releases the module stores.
func (s *Stores) Close() {
	if s == nil {
		return
	}
	for _, db := range []*store.Store{s.Registry, s.Filing, s.Accounting, s.Enforcement, s.Payments, s.Audit} {
		if db != nil {
			db.Close()
		}
	}
}
