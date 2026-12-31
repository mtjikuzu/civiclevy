package wiring

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"

	ledger "github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clearance"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/credential"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/disputecontract"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/registration"
	simaudit "github.com/mtjikuzu/civiclevy/internal/simulated/audit"
	"github.com/mtjikuzu/civiclevy/internal/simulated/enforcement"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// LocalDeliveryDestination is the built-in local destination delivered by the
// durable event dispatcher.
const LocalDeliveryDestination = "local"

// AfterPollHooks returns the hooks the event dispatcher runs after every poll,
// in the order production runs them. The binary's dispatcher loop and the
// end-to-end harness both take their list from here so a journey exercises the
// same hooks as production.
func (s *Services) AfterPollHooks() []func(context.Context) error {
	if s == nil {
		return nil
	}
	hooks := make([]func(context.Context) error, 0, 6)
	if s.Registration != nil {
		hooks = append(hooks, s.Registration.DispatchCustomsHolds, s.Registration.DispatchNotices)
	}
	if s.Party != nil {
		hooks = append(hooks, s.Party.RetryCompanyEntry)
	}
	if s.Registration != nil {
		hooks = append(hooks,
			s.Registration.DispatchDeregistrationFiling,
			s.Registration.DispatchDueChecks,
			s.Registration.DispatchDueRiskDeliveries,
		)
	}
	return hooks
}

// DispatchPass runs one event delivery pass: one dispatcher poll followed by
// every after-poll hook from AfterPollHooks. The hooks still run when the poll
// fails, matching the production loop, and all errors are joined. It is the
// stepped counterpart of Dispatcher.Run for callers that drive delivery on
// demand.
func (s *Services) DispatchPass(ctx context.Context) (delivery.Result, error) {
	if s == nil || s.Dispatcher == nil {
		return delivery.Result{}, errors.New("event dispatcher unavailable")
	}
	return runDispatchPass(ctx, s.Dispatcher, s.AfterPollHooks())
}

func runDispatchPass(ctx context.Context, dispatcher *delivery.Dispatcher, hooks []func(context.Context) error) (delivery.Result, error) {
	result, err := dispatcher.DispatchDue(ctx)
	for _, hook := range hooks {
		if hookErr := hook(ctx); hookErr != nil {
			err = errors.Join(err, hookErr)
		}
	}
	return result, err
}

// buildEventDelivery configures the durable event dispatcher from the
// environment and registers every local destination with its explicit
// subscriptions and grant.
func buildEventDelivery(st *store.Store, c clock.Clock, getenv func(string) string,
	logger *slog.Logger) (*delivery.Dispatcher, error) {
	return buildEventDeliveryWithFiling(st, nil, c, getenv, logger)
}

func buildEventDeliveryWithFiling(st, filingStore *store.Store, c clock.Clock,
	getenv func(string) string, logger *slog.Logger, loaders ...PackLoader) (*delivery.Dispatcher, error) {
	return buildEventDeliveryWithFilingReader(st, filingStore, c, getenv, logger, nil, loaders...)
}

type deliveryModuleStores struct {
	registrations    registrationSnapshotService
	filing           *store.Store
	accounting       *store.Store
	enforcement      *store.Store
	payments         *store.Store
	audit            *store.Store
	paymentsRegistry paymentsmodule.RegistryFacts

	handoffDouble delivery.EventSender
	paymentsJobs  *paymentsmodule.JobService
	enrichment    paymentsmodule.Enrichment
	filingFacts   paymentsmodule.FilingFacts
}

func buildEventDeliveryWithFilingReader(st, filingStore *store.Store, c clock.Clock,
	getenv func(string) string, logger *slog.Logger, reader filing.SnapshotReader, loaders ...PackLoader) (*delivery.Dispatcher, error) {
	return buildEventDeliveryWithModules(st, deliveryModuleStores{filing: filingStore},
		c, getenv, logger, reader, loaders...)
}

func buildEventDeliveryWithModules(st *store.Store, moduleStores deliveryModuleStores, c clock.Clock,
	getenv func(string) string, logger *slog.Logger, reader filing.SnapshotReader, loaders ...PackLoader) (*delivery.Dispatcher, error) {
	cfg, err := delivery.ConfigFromEnv(getenv)
	if err != nil {
		return nil, fmt.Errorf("configure event delivery: %w", err)
	}
	receiver := delivery.NewLocalReceiver(st, c, delivery.WithReceiverName(LocalDeliveryDestination))
	router, err := clearance.NewLocalTaskRouter(st, c)
	if err != nil {
		return nil, fmt.Errorf("configure task router: %w", err)
	}
	enforcementReceiver := newEnforcementReceiver(moduleStores.enforcement, c)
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
	accountingReceiver, err := newAccountingReceiver(moduleStores, c, pack)
	if err != nil {
		return nil, fmt.Errorf("configure accounting receiver: %w", err)
	}
	refundConsumer := closureRefundConsumer(moduleStores, pack, c)
	if err := registerModuleDestinations(registry, st, c, pack, moduleStores, signer); err != nil {
		return nil, err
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
	inbox := newFilingInbox(moduleStores.filing, c, pack, reader)
	instructions := newFilingInstructionReceiver(moduleStores.filing, c, pack)
	for _, destination := range outbox.TaskDestinationNames() {
		subscriptions := []delivery.Subscription{{
			EventType: outbox.TaskEventType, Destination: destination,
		}}
		var eventSender delivery.EventSender
		destinationGrant := grant
		var sender delivery.Sender = router
		switch destination {
		case outbox.TaskDestinationAccounting:
			subscriptions = append(subscriptions, delivery.Subscription{
				EventType: outbox.RefundClearanceEventType, Destination: destination,
			})
			subscriptions, eventSender = accountingDestinationSetup(subscriptions, accountingReceiver)
			sender = accountingTaskSender{router: router, refunds: refundConsumer}
		case outbox.TaskDestinationEnforcement:
			subscriptions, eventSender = enforcementDestinationSetup(subscriptions, enforcementReceiver)
		case outbox.TaskDestinationFiling:
			subscriptions, sender, destinationGrant = filingDestinationSetup(subscriptions, router,
				inbox, instructions)
			eventSender = filingEventSender{inbox: inbox}
		}
		if err := registry.Register(delivery.Destination{
			ID:            destination,
			Subscriptions: subscriptions,
			Grant:         destinationGrant,
			Sender:        sender,
			EventSender:   eventSender,
		}); err != nil {
			return nil, fmt.Errorf("configure event delivery: %w", err)
		}
	}
	options := append([]delivery.Option{
		delivery.WithSource(delivery.RegistrySource()),
		delivery.WithLogger(logger),
	}, moduleOutboxOptions(moduleStores)...)
	dispatcher := delivery.NewDispatcher(st, c, cfg, registry, options...)
	return dispatcher, nil
}

func registerModuleDestinations(registry *delivery.Registry, st *store.Store,
	c clock.Clock, pack *countrypack.Pack, moduleStores deliveryModuleStores,
	signer *credential.Signer,
) error {
	if moduleStores.accounting != nil {
		if err := registry.Register(accountingRegistrationView(moduleStores.accounting, moduleStores.registrations, pack)); err != nil {
			return fmt.Errorf("configure accounting registration view: %w", err)
		}
	}
	if moduleStores.paymentsJobs != nil {
		if err := registry.Register(paymentsJobDestination(moduleStores.paymentsJobs)); err != nil {
			return fmt.Errorf("configure Payments jobs: %w", err)
		}
	}
	if moduleStores.payments != nil {
		if err := registerPaymentsDestinations(registry, moduleStores, c, pack, signer); err != nil {
			return err
		}
	}
	return registerNoticeAndFilingDestinations(registry, st, c, pack, moduleStores.filing)
}

func registerPaymentsDestinations(registry *delivery.Registry, moduleStores deliveryModuleStores,
	c clock.Clock, pack *countrypack.Pack, signer *credential.Signer,
) error {
	if err := registry.Register(paymentsLiabilityFactDestination(moduleStores.payments, pack, c)); err != nil {
		return fmt.Errorf("configure Payments liability facts: %w", err)
	}
	paymentsRegistry := moduleStores.paymentsRegistry
	if paymentsRegistry == nil {
		if source, ok := moduleStores.registrations.(registryFactsService); ok {
			paymentsRegistry = NewRegistryFacts(source)
		}
	}
	ledger := NewLedgerFacts(moduleStores.accounting, pack)
	receiptSigner := PaymentReceiptSigner(signer)
	receiptTaxpayers := PaymentReceiptTaxpayers(paymentsRegistry)
	confirmer := newRefundSettlementConfirmer(moduleStores.registrations)
	if err := registry.Register(paymentsLedgerOutcomeDestination(
		moduleStores.payments, pack, c, receiptSigner, receiptTaxpayers)); err != nil {
		return fmt.Errorf("configure Payments ledger outcomes: %w", err)
	}
	if err := registry.Register(refundFlagDestination(moduleStores.payments, pack, c, ledger)); err != nil {
		return fmt.Errorf("configure Payments refund flags: %w", err)
	}
	filingFacts := moduleStores.filingFacts
	if filingFacts == nil {
		filingFacts = NewFilingFacts(moduleStores.filing)
	}
	if err := registry.Register(paymentsInstructionDestination(paymentsInstructionDeps{
		store: moduleStores.payments, clock: c, pack: pack, ledger: ledger,
		registry: paymentsRegistry, filing: filingFacts, enrichment: moduleStores.enrichment,
		signer: receiptSigner, taxpayers: receiptTaxpayers, confirmer: confirmer,
	})); err != nil {
		return fmt.Errorf("configure Payments instructions: %w", err)
	}
	if err := registry.Register(paymentsRefundAuditDestination(moduleStores.payments, c, pack)); err != nil {
		return fmt.Errorf("configure Payments refund audit: %w", err)
	}
	if err := registry.Register(paymentsRefundSettlementDestination(moduleStores.payments, c, confirmer)); err != nil {
		return fmt.Errorf("configure Payments refund settlement: %w", err)
	}
	if err := registry.Register(paymentsRefundReturnDestination(moduleStores.payments, c)); err != nil {
		return fmt.Errorf("configure Payments refund return: %w", err)
	}
	return nil
}

func moduleOutboxOptions(moduleStores deliveryModuleStores) []delivery.Option {
	var options []delivery.Option
	if moduleStores.filing != nil {
		options = append(options, delivery.WithSource(filingOutboxSource(moduleStores.filing)))
	}
	if moduleStores.accounting != nil {
		options = append(options, delivery.WithSource(accountingOutboxSource(moduleStores.accounting)))
	}
	if moduleStores.enforcement != nil {
		options = append(options, delivery.WithSource(enforcementOutboxSource(moduleStores.enforcement)))
	}
	if moduleStores.audit != nil {
		options = append(options, delivery.WithSource(auditOutboxSource(moduleStores.audit)))
	}
	if moduleStores.payments != nil {
		options = append(options, delivery.WithSource(paymentsOutboxSource(moduleStores.payments)))
	}
	return options
}

func newAccountingReceiver(stores deliveryModuleStores, c clock.Clock, pack *countrypack.Pack) (delivery.EventSender, error) {
	st := stores.accounting
	if st == nil {
		return nil, nil
	}
	service, err := accountingMovements(st, c, pack)
	if err != nil {
		return nil, err
	}
	handoffs := stores.handoffDouble
	if handoffs == nil {
		handoffs = ledger.HandoffReceiver{Store: st, Service: service, RequireImport: true,
			Intake: ledger.HandoffIntake{Pack: pack, Clock: c}}
	}
	dates := ledger.DueDateReceiver{Store: st, Clock: c, ObligationReference: filing.ObligationReference}
	holds := ledger.Holds{Store: st, Pack: pack, Clock: c, PublishApplied: publishInstructionApplied}
	moduleMessages := delivery.EventSenderFunc(func(ctx context.Context, dest string, event delivery.Event) error {
		if event.Type == ledger.ReliefHoldPlacedType || event.Type == ledger.ReliefHoldLiftedType {
			return holds.ReceiveRelief(ctx, event)
		}
		if action, ok := strings.CutPrefix(event.Type, disputecontract.TypePrefix); ok {
			return holds.ReceiveDispute(ctx, event.Source, event.ID, action, event.Subject, event.Data, publishRefusal)
		}
		if event.Type != filing.EventType(filing.ActionObligationDueDateChanged) {
			return handoffs.SendEvent(ctx, dest, event)
		}
		if event.Source != filing.Source {
			return ledger.ErrSourceNotAuthorised
		}
		return dates.Receive(ctx, event.ID, event.Subject, event.Data)
	})
	refunds := ledger.RefundReservations{Store: st, Pack: pack, Clock: c,
		PublishReserved: publishReserved, PublishReady: publishReady, PublishSettled: publishSettled,
		PublishReturned: publishReturned, PublishInterest: publishInterestCredited,
		PublishOffset:  publishOffsetApplied,
		PublishApplied: publishInstructionApplied, PublishRefusal: publishRefusal}
	plans := ledger.PlanActivations{Store: st, Pack: pack, Clock: c, PublishBooked: publishBooked,
		PublishUnwound: publishUnwound, PublishRefusal: publishRefusal}
	problems, err := ledger.NewProblemReceiver(st, pack, c, publishInstructionApplied)
	if err != nil {
		return nil, err
	}
	return accountingMessages(moduleMessages, service, problems, holds, refunds, plans), nil
}

type closureRefundReceiver interface {
	Consume(ctx context.Context, event outbox.Event) error
}

type accountingTaskSender struct {
	router  delivery.Sender
	refunds closureRefundReceiver
}

func (s accountingTaskSender) Send(ctx context.Context, destination string, event outbox.Event) error {
	if event.Type == outbox.RefundClearanceEventType {
		if s.refunds == nil {
			return fmt.Errorf("closure refund consumer unavailable")
		}
		return s.refunds.Consume(ctx, event)
	}
	return s.router.Send(ctx, destination, event)
}

func closureRefundConsumer(moduleStores deliveryModuleStores, pack *countrypack.Pack,
	c clock.Clock,
) closureRefundReceiver {
	if moduleStores.payments == nil {
		return nil
	}
	registry := moduleStores.paymentsRegistry
	if registry == nil {
		if source, ok := moduleStores.registrations.(registryFactsService); ok {
			registry = NewRegistryFacts(source)
		}
	}
	return closureRefundTaskConsumer{consumer: &paymentsmodule.ClosureRefundConsumer{
		Store: moduleStores.payments, Pack: pack, Clock: c,
		Ledger: NewLedgerFacts(moduleStores.accounting, pack), Registry: registry,
	}}
}

type closureTaskConsumer interface {
	Consume(ctx context.Context, task paymentsmodule.ClosureRefundTask) error
}

type closureRefundTaskConsumer struct {
	consumer closureTaskConsumer
}

func (c closureRefundTaskConsumer) Consume(ctx context.Context, event outbox.Event) error {
	if event.Type != outbox.RefundClearanceEventType {
		return fmt.Errorf("%w: unsupported closure refund event type %q",
			domain.ErrMalformedPayload, event.Type)
	}
	task, err := outbox.ReadTaskEvent(event)
	if err != nil {
		return err
	}
	if task.Destination != outbox.TaskDestinationAccounting || task.Payload.Action != paymentsmodule.ClosureRefundTaskAction {
		return fmt.Errorf("%w: unexpected closure refund task", domain.ErrMalformedPayload)
	}
	return c.consumer.Consume(ctx, paymentsmodule.ClosureRefundTask{
		CaseReference: task.Payload.CaseReference, Registration: task.Payload.Registration,
		RefundReference: task.Payload.RefundReference, TaxType: task.Payload.TaxType,
	})
}

func accountingDestinationSetup(subscriptions []delivery.Subscription,
	receiver delivery.EventSender,
) ([]delivery.Subscription, delivery.EventSender) {
	if receiver == nil {
		return subscriptions, nil
	}
	subscriptions = append(subscriptions, delivery.Subscription{
		Source:    filing.SourceName,
		EventType: filing.EventType(filing.ActionLiabilityHandoffRequested),
	}, delivery.Subscription{
		Source:    filing.SourceName,
		EventType: filing.EventType(filing.ActionObligationDueDateChanged),
	})
	subscriptions = append(subscriptions,
		delivery.Subscription{Source: enforcement.SourceName, EventType: ledger.ReliefHoldPlacedType},
		delivery.Subscription{Source: enforcement.SourceName, EventType: ledger.ReliefHoldLiftedType},
		delivery.Subscription{Source: simaudit.SourceName, EventType: disputecontract.TypePrefix + disputecontract.Placed},
		delivery.Subscription{Source: simaudit.SourceName, EventType: disputecontract.TypePrefix + disputecontract.Lifted},
		delivery.Subscription{Source: paymentsmodule.SourceName, EventType: paymentsmodule.PaymentClearedType},
	)
	for action := range paymentcontract.Instructions() {
		subscriptions = append(subscriptions, delivery.Subscription{Source: paymentsmodule.SourceName, EventType: paymentcontract.TypePrefix + action})
	}
	return subscriptions, receiver
}

// filingDestinationSender routes year end changes and filing resumptions to
// the Filing inbox and instruction comparison receiver while keeping clearance
// task events on the task router.
type filingDestinationSender struct {
	router       delivery.Sender
	inbox        *filing.ViewReceiver
	instructions *filing.InstructionReceiver
}

func (s filingDestinationSender) Send(ctx context.Context, destination string, event outbox.Event) error {
	if filing.IsAccreditationEventType(event.Type) {
		if s.inbox == nil {
			return fmt.Errorf("filing inbox unavailable for %s", event.Type)
		}
		converted, err := filingEventFromOutbox(event)
		if err != nil {
			return err
		}
		return s.inbox.Receive(ctx, destination, converted)
	}
	switch event.Type {
	case outbox.TaskEventType:
		return s.router.Send(ctx, destination, event)
	case outbox.EventType(outbox.ActionYearEndChange):
		return s.deliverYearEndChange(ctx, destination, event)
	case outbox.EventType(outbox.ActionFilingResumption):
		return s.deliverInstruction(ctx, destination, event)
	case filing.EventTypeFilingRegistrationStart, filing.EventTypeTypeRegistrationActivated,
		filing.EventTypeTypeRegistrationSuspended, filing.EventTypeTypeRegistrationReactivated,
		filing.EventTypeTypeStatusProposed, filing.EventTypeTypeStatusRejected,
		filing.EventTypeTypeStatusCancelled, filing.EventTypeTaxpayerStatusProposed,
		filing.EventTypeTaxpayerStatusRejected, filing.EventTypeTaxpayerStatusWithdrawn,
		filing.EventTypeTypeRegistrationClosed, filing.EventTypeTaxpayerDeregistered,
		filing.EventTypeTaxpayerDeceased,
		filing.EventTypeSuspensionExecuted, filing.EventTypeTaxpayerSuspended,
		filing.EventTypeTaxpayerDormant, filing.EventTypeTaxpayerReactivated,
		filing.EventTypeAccountBound,
		filing.EventTypeDetailsApproved, filing.EventTypeOfficeAssigned,
		filing.EventTypeTransferAccepted, filing.EventTypeSegmentationRecorded,
		filing.EventTypeAnnualSegmentation, filing.EventTypeTransferSegmentChanged,
		filing.EventTypeFrequencyApprove,
		filing.EventTypeMandateAccepted, filing.EventTypeMandateEnded,
		filing.EventTypeMandateExpired, filing.EventTypeMandateRevoked,
		filing.EventTypeMandateRenounced, filing.EventTypeMandateWithdrawn,
		filing.EventTypeRepresentativeRoleSuspended,
		filing.EventTypeRepresentativeRoleClosed,
		filing.EventTypeRepresentativeRoleReinstated:
		if s.inbox == nil {
			return fmt.Errorf("filing inbox unavailable for %s", event.Type)
		}
		converted, err := filingEventFromOutbox(event)
		if err != nil {
			return err
		}
		return s.inbox.Receive(ctx, destination, converted)
	default:
		return fmt.Errorf("filing destination received unsupported event type %q", event.Type)
	}
}

func (s filingDestinationSender) deliverYearEndChange(ctx context.Context, destination string,
	event outbox.Event,
) error {
	if s.inbox != nil {
		converted, err := filingEventFromOutbox(event)
		if err != nil {
			return err
		}
		if err := s.inbox.Receive(ctx, destination, converted); err != nil {
			return err
		}
	}
	return s.deliverInstruction(ctx, destination, event)
}

func (s filingDestinationSender) deliverInstruction(ctx context.Context, destination string,
	event outbox.Event,
) error {
	if s.instructions == nil {
		return nil
	}
	converted, err := filingEventFromOutbox(event)
	if err != nil {
		return err
	}
	return s.instructions.Receive(ctx, destination, converted)
}

func filingEventFromOutbox(event outbox.Event) (filing.Event, error) {
	data, err := json.Marshal(event.Data)
	if err != nil {
		return filing.Event{}, fmt.Errorf("encode filing event %s payload: %w", event.ID, err)
	}
	return filing.Event{
		ID:      event.ID,
		Source:  event.Source,
		Type:    event.Type,
		Subject: event.Subject,
		Time:    event.Time,
		Data:    data,
	}, nil
}

func ownerNoticeDestination(st *store.Store, c clock.Clock, pack *countrypack.Pack) delivery.Destination {
	receiver := registration.NewNoticeReceiver(st, c, pack)
	actions := make([]string, 0, len(pack.Notices))
	for action := range pack.Notices {
		actions = append(actions, action)
	}
	sort.Strings(actions)
	subscriptions := ownerNoticeSubscriptions(actions)
	return delivery.Destination{
		ID:            registration.NoticeDestination,
		Subscriptions: subscriptions,
		Grant: auth.Principal{Fields: []string{
			"/amount", "/channel", "/component", "/covers_from", "/covers_to", "/cutoff", "/document",
			"/document_sha256", "/from", "/interest_due", "/issue_reference", "/liability_reference", "/penalty_kind",
			"/statement_type", "/to",
			"/action", "/assessed_tax_due", "/assessment_notice_number", "/change_summary",
			"/changed_fields", "/changes", "/corrections", "/currency", "/declared_tax_due",
			"/digest", "/due_date", "/effective_date", "/filed_at", "/filed_on", "/kind",
			"/next_state", "/notice_number", "/obligation", "/offset_days", "/period_end",
			"/period_start", "/previous_state", "/prior_version", "/reason", "/receipt_reference",
			"/registration_reference", "/return", "/return_type", "/revision", "/schema_id",
			"/schema_version", "/step", "/target", "/target_kind", "/tax_due_change", "/tax_type",
			"/taxpayer_reference", "/version",
			"/account_reference", "/payment_reference", "/value_date", "/registered_at",
			"/verification_url", "/recipient_cipher",
			"/claim_reference", "/refund_reference", "/approved_amount", "/net_residual",
			"/interest", "/voucher_number", "/amount_paid", "/class", "/source_party",
		}},
		Sender: delivery.NewReceiverSender(receiver),
		EventSender: delivery.EventSenderFunc(func(ctx context.Context, destination string, event delivery.Event) error {
			if event.Source == accountingcontract.Source {
				if event.Type == accountingcontract.EventType("statement_issued") {
					return receiver.ReceiveStatementNotice(ctx, destination, event)
				}
				return receiver.ReceiveChargeNotice(ctx, destination, event)
			}
			if event.Source == paymentsmodule.Source {
				return receiver.ReceivePaymentNotice(ctx, destination, event)
			}
			return receiver.SendEvent(ctx, destination, event)
		}),
	}
}

func ownerNoticeSubscriptions(actions []string) []delivery.Subscription {
	subscriptions := make([]delivery.Subscription, 0, len(actions))
	// All charge notice families share one Accounting subscription.
	subscriptions = append(subscriptions, delivery.Subscription{Source: accountingcontract.SourceName, EventType: accountingcontract.EventType("charge_posted")})
	for _, action := range actions {
		if subscription, ok := ownerNoticeSubscription(action); ok {
			subscriptions = append(subscriptions, subscription)
		}
	}
	return subscriptions
}

func ownerNoticeSubscription(action string) (delivery.Subscription, bool) {
	switch {
	case registration.IsChargeNoticeFamily(action):
		return delivery.Subscription{}, false
	case action == registration.StatementNoticeFamily:
		return delivery.Subscription{Source: accountingcontract.SourceName, EventType: accountingcontract.EventType("statement_issued")}, true
	case registration.IsPaymentNoticeFamily(action):
		return delivery.Subscription{Source: paymentsmodule.SourceName, EventType: registration.PaymentNoticeEventType(action)}, true
	case strings.HasPrefix(action, "filing_"):
		return delivery.Subscription{Source: filing.SourceName, EventType: filing.EventType(action)}, true
	default:
		return delivery.Subscription{EventType: outbox.EventType(action), Action: action}, true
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
