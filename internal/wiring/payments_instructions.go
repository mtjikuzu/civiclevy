package wiring

import (
	"context"

	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/server"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const paymentsInstructionDestinationID = "payments"

// paymentsInstructionDestination consumes Accounting's answers to Payments instructions.
func paymentsInstructionDestination(st *store.Store, c clock.Clock, pack *countrypack.Pack,
	ledger paymentsmodule.LedgerFacts, registry paymentsmodule.RegistryFacts,
) delivery.Destination {
	consumer := paymentsmodule.NewAnswerConsumer(st, c, paymentsmodule.RefundAnswerHandlers(ledger, c, pack, registry))
	return delivery.Destination{
		ID: paymentsInstructionDestinationID,
		Subscriptions: []delivery.Subscription{
			{
				Source:    accountingcontract.SourceName,
				EventType: accountingcontract.EventType(paymentsmodule.RefundReservedAction),
			},
			{
				Source:    accountingcontract.SourceName,
				EventType: accountingcontract.EventType(accountingcontract.ActionInstructionApplied),
			},
			{
				Source:    accountingcontract.SourceName,
				EventType: accountingcontract.EventType(accountingcontract.ActionInstructionRefused),
			},
		},
		Grant: auth.Principal{Fields: []string{"*"}},
		EventSender: delivery.EventSenderFunc(func(ctx context.Context, _ string, event delivery.Event) error {
			return consumer.Consume(ctx, event)
		}),
	}
}

func paymentsInstructionRoutes(st *store.Store, c clock.Clock) []server.Option {
	if st == nil || c == nil {
		return nil
	}
	handler := paymentsmodule.NewInstructionHandler(st, c)
	return []server.Option{server.WithRoute(paymentsmodule.InstructionsPath, handler)}
}
