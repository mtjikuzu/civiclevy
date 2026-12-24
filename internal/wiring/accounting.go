package wiring

import (
	"context"

	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/simulated/accounting"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// OpenAccountingStore opens a store on url whose connections switch to the
// simulated accounting runtime role and set search_path to accounting. Callers
// apply registry migrations first.
func OpenAccountingStore(ctx context.Context, url string, opts ...store.Option) (*store.Store, error) {
	options := []store.Option{
		store.WithSchema(accounting.Schema),
		store.WithRuntimeRole(accounting.RuntimeRole),
		store.WithVersionTable(accounting.VersionTable),
		store.WithMigrations(accounting.Migrations()),
		store.WithSchemaBootstrap(accounting.Schema),
	}
	options = append(options, opts...)
	return store.New(ctx, url, options...)
}

// accountingOutboxSource describes the accounting outbox to the shared
// delivery dispatcher.
func accountingOutboxSource(st *store.Store) delivery.Source {
	return delivery.Source{
		Name:              accounting.SourceName,
		CloudEventsSource: accounting.Source,
		Store:             st,
		Tables: delivery.TableNames{
			Outbox:      "accounting.outbox",
			Deliveries:  "accounting.event_delivery",
			Attempts:    "accounting.event_delivery_attempt",
			DeadLetters: "accounting.event_dead_letter",
		},
		Decode: decodeAccountingEnvelope,
	}
}

func decodeAccountingEnvelope(raw []byte) (delivery.Event, error) {
	event, err := accounting.DecodeEvent(raw)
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
