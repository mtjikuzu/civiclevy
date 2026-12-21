package main

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clearance"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/credential"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/registration"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// LocalDeliveryDestination is the built-in local destination delivered by the
// durable event dispatcher.
const LocalDeliveryDestination = "local"

// buildEventDelivery configures the durable event dispatcher from the
// environment and registers every local destination with its explicit
// subscriptions and grant.
func buildEventDelivery(st *store.Store, c clock.Clock, getenv func(string) string,
	logger *slog.Logger) (*delivery.Dispatcher, error) {
	cfg, err := delivery.ConfigFromEnv(getenv)
	if err != nil {
		return nil, fmt.Errorf("configure event delivery: %w", err)
	}
	receiver := delivery.NewLocalReceiver(st, c, delivery.WithReceiverName(LocalDeliveryDestination))
	router, err := clearance.NewLocalTaskRouter(st, c)
	if err != nil {
		return nil, fmt.Errorf("configure task router: %w", err)
	}
	registry := delivery.NewRegistry()
	grant := auth.Principal{Fields: []string{"*"}}
	if err := registry.Register(delivery.Destination{
		ID:            LocalDeliveryDestination,
		Subscriptions: []delivery.Subscription{{EventType: outbox.EventType("*")}},
		Grant:         grant,
		Sender:        delivery.NewReceiverSender(receiver),
	}); err != nil {
		return nil, fmt.Errorf("configure event delivery: %w", err)
	}
	signer, err := credentialSigner(c)
	if err != nil {
		return nil, fmt.Errorf("configure event delivery: %w", err)
	}
	credentialConsumer := registration.NewCredentialConsumer(st, c, signer)
	if err := registry.Register(delivery.Destination{
		ID: outbox.DestinationCredentials,
		Subscriptions: []delivery.Subscription{
			{EventType: outbox.EventType(registration.ActionCompleted)},
			{EventType: outbox.EventType(registration.ActionTypeRegistrationActivated)},
			{EventType: outbox.EventType(outbox.ActionCertificateReplacement)},
			{EventType: outbox.EventType(outbox.ActionDeregistrationNotice)},
		},
		Grant:  grant,
		Sender: delivery.NewReceiverSender(credentialConsumer),
	}); err != nil {
		return nil, fmt.Errorf("configure event delivery: %w", err)
	}
	yearEndFiling := registration.NewYearEndFilingConsumer(st, c)
	resumptionFiling := registration.NewFilingResumptionConsumer(st, c)
	for _, destination := range outbox.TaskDestinationNames() {
		subscriptions := []delivery.Subscription{{
			EventType: outbox.TaskEventType, Destination: destination,
		}}
		if destination == outbox.TaskDestinationAccounting {
			subscriptions = append(subscriptions, delivery.Subscription{
				EventType: outbox.RefundClearanceEventType, Destination: destination,
			})
		}
		var sender delivery.Sender = router
		if destination == outbox.TaskDestinationFiling {
			subscriptions = append(subscriptions,
				delivery.Subscription{
					EventType:   outbox.EventType(outbox.ActionYearEndChange),
					Destination: outbox.DestinationFiling,
				},
				delivery.Subscription{
					EventType: outbox.EventType(outbox.ActionFilingResumption),
				},
			)
			sender = filingDestinationSender{
				router: router, yearEnd: yearEndFiling, resumption: resumptionFiling,
			}
		}
		if err := registry.Register(delivery.Destination{
			ID:            destination,
			Subscriptions: subscriptions,
			Grant:         grant,
			Sender:        sender,
		}); err != nil {
			return nil, fmt.Errorf("configure event delivery: %w", err)
		}
	}
	dispatcher := delivery.NewDispatcher(st, c, cfg, registry, delivery.WithLogger(logger))
	return dispatcher, nil
}

// filingDestinationSender routes year end changes and filing resumptions to
// the local Filing consumers while keeping clearance task events on the task
// router.
type filingDestinationSender struct {
	router     delivery.Sender
	yearEnd    delivery.Receiver
	resumption delivery.Receiver
}

func (s filingDestinationSender) Send(ctx context.Context, destination string, event outbox.Event) error {
	switch event.Type {
	case outbox.TaskEventType:
		return s.router.Send(ctx, destination, event)
	case outbox.EventType(outbox.ActionYearEndChange):
		return s.yearEnd.Receive(ctx, destination, event)
	case outbox.EventType(outbox.ActionFilingResumption):
		return s.resumption.Receive(ctx, destination, event)
	default:
		return fmt.Errorf("filing destination received unsupported event type %q", event.Type)
	}
}

// startEventDelivery runs the dispatcher until ctx is cancelled.
func credentialSigner(c clock.Clock, loaders ...packLoader) (*credential.Signer, error) {
	loadPack := countrypack.Default
	if len(loaders) > 0 && loaders[0] != nil {
		loadPack = loaders[0]
	}
	pack, err := loadPack(c)
	if err != nil {
		return nil, fmt.Errorf("load country pack: %w", err)
	}
	return credential.NewSigner(pack)
}

func startEventDelivery(ctx context.Context, dispatcher *delivery.Dispatcher) {
	if dispatcher == nil {
		return
	}
	go dispatcher.Run(ctx)
}
