package main

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/mtjikuzu/civiclevy/internal/clearance"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// LocalDeliveryDestination is the built-in local destination delivered by the
// durable event dispatcher.
const LocalDeliveryDestination = "local"

// buildEventDelivery configures the durable event dispatcher from the
// environment and wires the local deduplicating receiver.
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
	senders := map[string]delivery.Sender{
		LocalDeliveryDestination: delivery.NewReceiverSender(receiver),
	}
	for _, destination := range outbox.TaskDestinationNames() {
		senders[destination] = router
	}
	dispatcher := delivery.NewDispatcher(st, c, cfg, senders, delivery.WithLogger(logger))
	return dispatcher, nil
}

// startEventDelivery runs the dispatcher until ctx is cancelled.
func startEventDelivery(ctx context.Context, dispatcher *delivery.Dispatcher) {
	if dispatcher == nil {
		return
	}
	go dispatcher.Run(ctx)
}
