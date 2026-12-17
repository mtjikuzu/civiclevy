package main

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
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
	dispatcher := delivery.NewDispatcher(st, c, cfg, map[string]delivery.Sender{
		LocalDeliveryDestination: delivery.NewReceiverSender(receiver),
	}, delivery.WithLogger(logger))
	return dispatcher, nil
}

// startEventDelivery runs the dispatcher until ctx is cancelled.
func startEventDelivery(ctx context.Context, dispatcher *delivery.Dispatcher) {
	if dispatcher == nil {
		return
	}
	go dispatcher.Run(ctx)
}
