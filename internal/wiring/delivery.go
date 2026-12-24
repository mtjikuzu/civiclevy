package wiring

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
	return buildEventDeliveryWithFiling(st, nil, c, getenv, logger)
}

func buildEventDeliveryWithFiling(st, filingStore *store.Store, c clock.Clock,
	getenv func(string) string, logger *slog.Logger, loaders ...PackLoader) (*delivery.Dispatcher, error) {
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
	pack, signer, err := deliveryDependencies(c, loaders...)
	if err != nil {
		return nil, fmt.Errorf("configure event delivery: %w", err)
	}
	if err := registry.Register(ownerNoticeDestination(st, c, pack)); err != nil {
		return nil, fmt.Errorf("configure owner notices: %w", err)
	}
	credentialConsumer := registration.NewCredentialConsumer(st, c, signer, pack)
	if err := registry.Register(delivery.Destination{
		ID: outbox.DestinationCredentials,
		Subscriptions: []delivery.Subscription{
			{EventType: outbox.EventType(registration.ActionCompleted)},
			{EventType: outbox.EventType(registration.ActionTypeRegistrationActivated)},
			{EventType: outbox.EventType(outbox.ActionCertificateReplacement)},
			{EventType: outbox.EventType(outbox.ActionDeregistrationNotice)},
			{EventType: outbox.EventType(outbox.ActionDeregistrationCertificate)},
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
	options := []delivery.Option{
		delivery.WithSource(delivery.RegistrySource()),
		delivery.WithLogger(logger),
	}
	if filingStore != nil {
		options = append(options, delivery.WithSource(filingOutboxSource(filingStore)))
	}
	dispatcher := delivery.NewDispatcher(st, c, cfg, registry, options...)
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

func ownerNoticeDestination(st *store.Store, c clock.Clock, pack *countrypack.Pack) delivery.Destination {
	subscriptions := make([]delivery.Subscription, 0, len(pack.Notices))
	for action := range pack.Notices {
		subscriptions = append(subscriptions, delivery.Subscription{EventType: outbox.EventType(action), Action: action})
	}
	return delivery.Destination{
		ID:            registration.NoticeDestination,
		Subscriptions: subscriptions,
		Grant:         auth.Principal{Fields: []string{"/action", "/target", "/revision", "/registration_reference", "/tax_type", "/effective_date"}},
		Sender:        delivery.NewReceiverSender(registration.NewNoticeReceiver(st, c, pack)),
	}
}

func deliveryDependencies(c clock.Clock, loaders ...PackLoader) (*countrypack.Pack, *credential.Signer, error) {
	loadPack := countrypack.Default
	if len(loaders) > 0 && loaders[0] != nil {
		loadPack = loaders[0]
	}
	pack, err := loadPack(c)
	if err != nil {
		return nil, nil, fmt.Errorf("load country pack: %w", err)
	}
	signer, err := credential.NewSigner(pack)
	return pack, signer, err
}
