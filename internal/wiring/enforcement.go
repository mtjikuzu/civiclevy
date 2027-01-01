package wiring

import (
	"context"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/simulated/enforcement"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// OpenEnforcementStore opens a store on url whose connections switch to the
// simulated enforcement runtime role and set search_path to enforcement.
// Callers apply registry migrations first.
func OpenEnforcementStore(ctx context.Context, url string, opts ...store.Option) (*store.Store, error) {
	options := []store.Option{
		store.WithSchema(enforcement.Schema),
		store.WithRuntimeRole(enforcement.RuntimeRole),
		store.WithVersionTable(enforcement.VersionTable),
		store.WithMigrations(enforcement.Migrations()),
		store.WithSchemaBootstrap(enforcement.Schema),
	}
	options = append(options, opts...)
	return store.New(ctx, url, options...)
}

// enforcementOutboxSource describes the enforcement outbox to the shared
// delivery dispatcher.
func enforcementOutboxSource(st *store.Store) delivery.Source {
	return delivery.Source{
		OfficeScope:       systemOnlyScope,
		Name:              enforcement.SourceName,
		CloudEventsSource: enforcement.Source,
		Store:             st,
		Tables: delivery.TableNames{
			Outbox:      "enforcement.outbox",
			Deliveries:  "enforcement.event_delivery",
			Attempts:    "enforcement.event_delivery_attempt",
			DeadLetters: "enforcement.event_dead_letter",
		},
		Decode: decodeEnforcementEnvelope,
	}
}

func decodeEnforcementEnvelope(raw []byte) (delivery.Event, error) {
	event, err := enforcement.DecodeEvent(raw)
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

func newEnforcementReceiver(st *store.Store, c clock.Clock) *enforcement.Receiver {
	if st == nil {
		return nil
	}
	return enforcement.NewReceiver(st, c)
}

func enforcementDestinationSetup(subscriptions []delivery.Subscription,
	receiver *enforcement.Receiver,
) ([]delivery.Subscription, delivery.EventSender) {
	if receiver == nil {
		return subscriptions, nil
	}
	subscriptions = append(subscriptions, delivery.Subscription{
		Source:    filing.SourceName,
		EventType: filing.EventType(filing.ActionNonFilerCaseRequested),
	})
	return subscriptions, receiver
}
