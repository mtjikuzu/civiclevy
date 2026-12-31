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
	paymentsInstructionDestinationID      = "payments"
	paymentsRefundAuditDestinationID      = "payments-refund-audit"
	paymentsRefundSettlementDestinationID = "payments-refund-settlement"
	paymentsRefundReturnDestinationID     = "payments-refund-return"
	paymentsLedgerOutcomeDestinationID    = "payments-ledger-outcomes"
)

type paymentsInstructionDeps struct {
	store      *store.Store
	clock      clock.Clock
	pack       *countrypack.Pack
	ledger     paymentsmodule.LedgerFacts
	registry   paymentsmodule.RegistryFacts
	filing     paymentsmodule.FilingFacts
	enrichment paymentsmodule.Enrichment
	signer     paymentsmodule.PaymentReceiptSigner
	taxpayers  paymentsmodule.PaymentReceiptTaxpayers
	confirmer  paymentsmodule.RefundSettlementConfirmer
}

func paymentsInstructionHandlers(deps paymentsInstructionDeps) map[string]paymentsmodule.InstructionAnswerHandler {
	handlers := paymentsmodule.RefundAnswerHandlersWithEnrichment(
		deps.ledger, deps.clock, deps.pack, deps.registry, deps.filing, deps.enrichment, deps.confirmer)
	for message, handler := range paymentsmodule.PlanAnswerHandlers(deps.store, deps.clock) {
		handlers[message] = handler
	}
	for message, handler := range paymentsmodule.PaymentAnswerHandlers(
		deps.clock, deps.pack, deps.signer, deps.taxpayers) {
		handlers[message] = handler
	}
	return handlers
}

// paymentsLedgerOutcomeDestination consumes the ledger's outcome events for
// cleared payment parts.
func paymentsLedgerOutcomeDestination(st *store.Store, pack *countrypack.Pack,
	c clock.Clock, signer paymentsmodule.PaymentReceiptSigner,
	taxpayers paymentsmodule.PaymentReceiptTaxpayers,
) delivery.Destination {
	consumer := paymentsmodule.NewPaymentOutcomeConsumer(st, pack, c, signer, taxpayers)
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
			{
				Source:    accountingcontract.SourceName,
				EventType: accountingcontract.EventType(accountingcontract.ActionPaymentProblemClosed),
			},
		},
		Grant: auth.Principal{Fields: []string{"*"}},
		EventSender: delivery.EventSenderFunc(func(ctx context.Context, _ string, event delivery.Event) error {
			return consumer.Consume(ctx, event)
		}),
	}
}

// paymentsInstructionDestination consumes Accounting's answers to Payments instructions.
func paymentsInstructionDestination(deps paymentsInstructionDeps) delivery.Destination {
	consumer := paymentsmodule.NewAnswerConsumer(deps.store, deps.clock, paymentsInstructionHandlers(deps))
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
				EventType: accountingcontract.EventType(accountingcontract.ActionRefundInterestCredited),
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

// paymentsRefundSettlementDestination marks a claim paid once Accounting
// confirms the refund payable settled.
func paymentsRefundSettlementDestination(st *store.Store, c clock.Clock,
	confirmer paymentsmodule.RefundSettlementConfirmer,
) delivery.Destination {
	consumer := paymentsmodule.NewRefundSettlementConsumer(st, c, confirmer)
	return delivery.Destination{
		ID: paymentsRefundSettlementDestinationID,
		Subscriptions: []delivery.Subscription{{
			Source:    accountingcontract.SourceName,
			EventType: accountingcontract.EventType(paymentsmodule.RefundSettledAction),
		}},
		Grant: auth.Principal{Fields: []string{"*"}},
		EventSender: delivery.EventSenderFunc(func(ctx context.Context, _ string, event delivery.Event) error {
			return consumer.Consume(ctx, event)
		}),
	}
}

// paymentsRefundReturnDestination marks a claim returned and suspends its
// payout account once Accounting returns the payout to credit.
func paymentsRefundReturnDestination(st *store.Store, c clock.Clock) delivery.Destination {
	consumer := paymentsmodule.NewRefundReturnConsumer(st, c)
	return delivery.Destination{
		ID: paymentsRefundReturnDestinationID,
		Subscriptions: []delivery.Subscription{{
			Source:    accountingcontract.SourceName,
			EventType: accountingcontract.EventType(paymentsmodule.RefundReturnedAction),
		}},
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
