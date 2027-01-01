package payments

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	"github.com/mtjikuzu/civiclevy/internal/simulated/sender"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// The intake endpoint is available only in the explicitly selected simulation mode.
const (
	Path          = "/api/v1/simulated-payments/messages"
	ModeEnv       = "CIVICLEVY_PAYMENTS_MODE"
	ModeSimulated = "simulated"
)

// NewHandler checks mode and role even on a replay of an earlier request.
func NewHandler(st *store.Store, c clock.Clock, scale int, mode string, enqueue sender.EnqueueFunc) http.Handler {
	cfg := sender.Config{Path: Path, Name: "Payments", Source: Source, Prefix: paymentcontract.SimulatedSenderPrefix,
		Build: BuildMessage, FamilyOf: messageFamily, Enqueue: enqueue}
	return cfg.Handler(st, c, scale, mode)
}

func messageFamily(message sender.Outgoing) (string, bool) {
	return paymentcontract.FamilyForMessage(message.EventType)
}
