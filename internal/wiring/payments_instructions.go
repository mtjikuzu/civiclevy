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

const (
	paymentsInstructionDestinationID   = "payments"
	paymentsRefundAuditDestinationID   = "payments-refund-audit"
	paymentsLedgerOutcomeDestinationID = "payments-ledger-outcomes"
)

func paymentsInstructionHandlers(st *store.Store, c clock.Clock, pack *countrypack.Pack,
	ledger paymentsmodule.LedgerFacts, registry paymentsmodule.RegistryFacts,
	filing paymentsmodule.FilingFacts, enrichment paymentsmodule.Enrichment,
) map[string]paymentsmodule.InstructionAnswerHandler {
	handlers := paymentsmodule.RefundAnswerHandlersWithEnrichment(ledger, c, pack, registry, filing, enrichment)
	for message, handler := range paymentsmodule.PlanAnswerHandlers(st, c) {
		handlers[message] = handler
	}
	for message, handler := range paymentsmodule.PaymentAnswerHandlers(c) {
		handlers[message] = handler
	}
	return handlers
}

// paymentsLedgerOutcomeDestination consumes the ledger's outcome events for
// cleared payment parts.
func paymentsLedgerOutcomeDestination(st *store.Store, pack *countrypack.Pack,
	c clock.Clock,
) delivery.Destination {
	consumer := paymentsmodule.NewPaymentOutcomeConsumer(st, pack, c)
	return delivery.Destination{
		ID: paymentsLedgerOutcomeDestinationID,
		Subscriptions: []delivery.Subscription{
			{
				Source:    accountingcontract.SourceName,
				EventType: accountingcontract.EventType(paymentsmodule.PaymentAllocatedAction),
			},
			{
				Source:    accountingcontract.SourceName,
				EventType: accountingcontract.EventType(paymentsmodule.PaymentHeldInSuspenseAction),
			},
			{
				Source:    accountingcontract.SourceName,
				EventType: accountingcontract.EventType(paymentsmodule.SuspenseClearedAction),
			},
			{
				Source:    accountingcontract.SourceName,
				EventType: accountingcontract.EventType(paymentsmodule.PaymentReversedAction),
			},
		},
		Grant: auth.Principal{Fields: []string{"*"}},
		EventSender: delivery.EventSenderFunc(func(ctx context.Context, _ string, event delivery.Event) error {
			return consumer.Consume(ctx, event)
		}),
	}
}

// paymentsInstructionDestination consumes Accounting's answers to Payments instructions.
func paymentsInstructionDestination(st *store.Store, c clock.Clock, pack *countrypack.Pack,
	ledger paymentsmodule.LedgerFacts, registry paymentsmodule.RegistryFacts,
	filing paymentsmodule.FilingFacts, enrichment paymentsmodule.Enrichment,
) delivery.Destination {
	consumer := paymentsmodule.NewAnswerConsumer(st, c,
		paymentsInstructionHandlers(st, c, pack, ledger, registry, filing, enrichment))
	return delivery.Destination{
		ID: paymentsInstructionDestinationID,
		Subscriptions: []delivery.Subscription{
			{
				Source:    accountingcontract.SourceName,
				EventType: accountingcontract.EventType(paymentsmodule.RefundReservedAction),
			},
			{
				Source:    accountingcontract.SourceName,
				EventType: accountingcontract.EventType(paymentsmodule.RefundReadyAction),
			},
			{
				Source:    accountingcontract.SourceName,
				EventType: accountingcontract.EventType(accountingcontract.ActionRefundOffsetApplied),
			},
			{
				Source:    accountingcontract.SourceName,
				EventType: accountingcontract.EventType(paymentsmodule.PlanBookedAction),
			},
			{
				Source:    accountingcontract.SourceName,
				EventType: accountingcontract.EventType(paymentsmodule.PlanSettledAction),
			},
			{
				Source:    accountingcontract.SourceName,
				EventType: accountingcontract.EventType(paymentsmodule.PlanUnwoundAction),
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

// paymentsRefundAuditDestination samples released green refund claims once
// Accounting confirms the refund is paid.
func paymentsRefundAuditDestination(st *store.Store, c clock.Clock,
	pack *countrypack.Pack,
) delivery.Destination {
	audit := paymentsmodule.NewPaidRefundAudit(st, pack, c)
	return delivery.Destination{
		ID: paymentsRefundAuditDestinationID,
		Subscriptions: []delivery.Subscription{{
			Source:    accountingcontract.SourceName,
			EventType: accountingcontract.EventType(paymentsmodule.RefundSettledAction),
		}},
		Grant: auth.Principal{Fields: []string{"*"}},
		EventSender: delivery.EventSenderFunc(func(ctx context.Context, _ string, event delivery.Event) error {
			return audit.Consume(ctx, event)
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
