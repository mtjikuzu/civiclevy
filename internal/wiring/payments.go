package wiring

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/simulated/sender"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// OpenPaymentsStore opens a store on url whose connections switch to the
// Payments runtime role and resolve payments before core. Callers apply
// registry migrations first.
func OpenPaymentsStore(ctx context.Context, url string, opts ...store.Option) (*store.Store, error) {
	return paymentsmodule.OpenStore(ctx, url, opts...)
}

// WithPaymentsStore supplies the Payments schema store to the services
// Build constructs.
func WithPaymentsStore(st *store.Store) BuildOption {
	return func(o *buildOptions) { o.paymentsStore = st }
}

func paymentsOutboxSource(st *store.Store) delivery.Source {
	return delivery.Source{
		OfficeScope: paymentsOfficeScope,
		Name:        paymentsmodule.SourceName, CloudEventsSource: paymentsmodule.Source, Store: st,
		Tables: delivery.TableNames{Outbox: "payments.outbox", Deliveries: "payments.event_delivery",
			Attempts: "payments.event_delivery_attempt", DeadLetters: "payments.event_dead_letter"},
		Decode: decodePaymentEnvelope,
	}
}

var paymentsOutboxActions = map[string]struct{}{
	paymentsmodule.ActionPaymentCleared:         {},
	paymentsmodule.PaymentReceiptedAction:       {},
	paymentsmodule.TouristClaimIssuedAction:     {},
	paymentsmodule.PaymentOrderIssuedAction:     {},
	paymentsmodule.PayoutAccountChangedAction:   {},
	paymentsmodule.RefundSetOffNotifiedAction:   {},
	paymentsmodule.RefundSettledNotifiedAction:  {},
	paymentsmodule.RefundClaimDecidedAction:     {},
	paymentsmodule.RefundAuditSampledAction:     {},
	paymentsmodule.PayoutAccountRequiredAction:  {},
	paymentsmodule.PlanCompletedAction:          {},
	paymentsmodule.PlanInstalmentReminderAction: {},
	paymentsmodule.PlanInGraceAction:            {},
	paymentsmodule.PlanReducedAction:            {},
	paymentsmodule.PlanDefaultedAction:          {},
	paymentsmodule.PaymentReturnNotifiedAction:  {},
	paymentsmodule.ChequeDishonouredAction:      {},
	paymentsmodule.RefundReturnedNotifiedAction: {},
}

func decodePaymentEnvelope(raw []byte) (delivery.Event, error) {
	event, err := decodeSenderEnvelope(raw, paymentcontract.TypePrefix)
	if err != nil {
		return delivery.Event{}, err
	}
	_, instruction := paymentcontract.Instructions()[event.Action]
	_, knownOutbox := paymentsOutboxActions[event.Action]
	switch {
	case instruction && event.Source != paymentsmodule.Source:
		event.PayloadError = accounting.ErrSourceNotAuthorised
	case !instruction && !knownOutbox:
		event.PayloadError = domain.ErrMalformedPayload
	}
	return event, nil
}

func decodeSenderEnvelope(raw []byte, prefix string) (delivery.Event, error) {
	var e sender.Event
	if err := json.Unmarshal(raw, &e); err != nil {
		return delivery.Event{}, err
	}
	action, prefixed := strings.CutPrefix(e.Type, prefix)
	event := delivery.Event{SpecVersion: e.SpecVersion, ID: e.ID, Source: e.Source, Type: e.Type,
		Subject: e.Subject, Time: e.Time, Sequence: e.Sequence, Data: e.Data, Action: action}
	if !prefixed || e.SpecVersion != "1.0" || e.ID == "" || e.Subject == "" || e.Time.IsZero() || e.Sequence < 1 {
		event.PayloadError = domain.ErrMalformedPayload
	}
	return event, nil
}

func publishRefusal(ctx context.Context, tx pgx.Tx, id string, at time.Time, r accounting.InstructionRefused) error {
	return accountingcontract.AppendReply(ctx, tx, "instruction-refused-"+id, accountingcontract.ActionInstructionRefused, r.Reference, at, r)
}

func publishInstructionApplied(ctx context.Context, tx pgx.Tx, at time.Time, r accounting.InstructionApplied) error {
	return accountingcontract.AppendReply(ctx, tx, "instruction-applied:"+r.Message+":"+r.Reference,
		accountingcontract.ActionInstructionApplied, r.Subject, at, r)
}

func publishProblemClosed(ctx context.Context, tx pgx.Tx, at time.Time, r accounting.PaymentProblemClosed) error {
	return accountingcontract.AppendReply(ctx, tx, "payment-problem-closed:"+r.ProblemReference,
		accountingcontract.ActionPaymentProblemClosed, r.PaymentReference, at, r)
}

func publishReserved(ctx context.Context, tx pgx.Tx, id string, at time.Time, r accounting.RefundReserved) error {
	return accountingcontract.AppendReply(ctx, tx, "refund-reserved-"+id, "refund_reserved", r.RefundReference, at, r)
}

func publishReady(ctx context.Context, tx pgx.Tx, id string, at time.Time, r accounting.RefundReady) error {
	return accountingcontract.AppendReply(ctx, tx, "refund-ready-"+id, "refund_ready", r.RefundReference, at, r)
}

func publishSettled(ctx context.Context, tx pgx.Tx, id string, at time.Time, r accounting.RefundJournal) error {
	return accountingcontract.AppendReply(ctx, tx, "refund-settled-"+id, "refund_settled", r.RefundReference, at, r)
}

func publishBooked(ctx context.Context, tx pgx.Tx, id string, at time.Time, r accounting.PlanBooked) error {
	return accountingcontract.AppendReply(ctx, tx, "plan-booked-"+id, "plan_booked", r.PlanReference, at, r)
}

func publishUnwound(ctx context.Context, tx pgx.Tx, id string, at time.Time, r accounting.PlanJournal) error {
	return accountingcontract.AppendReply(ctx, tx, "plan-unwound-"+id, "plan_unwound", r.PlanReference, at, r)
}

func publishReturned(ctx context.Context, tx pgx.Tx, id string, at time.Time, r accounting.RefundJournal) error {
	return accountingcontract.AppendReply(ctx, tx, "refund-returned-"+id, "refund_returned", r.RefundReference, at, r)
}

func publishInterestCredited(ctx context.Context, tx pgx.Tx, id string, at time.Time, r accounting.RefundInterestCredited) error {
	return accountingcontract.AppendReply(ctx, tx, "refund-interest-credited-"+id,
		accountingcontract.ActionRefundInterestCredited, r.RefundReference, at, r)
}

func publishOffsetApplied(ctx context.Context, tx pgx.Tx, id string, at time.Time, r accounting.RefundOffsetApplied) error {
	return accountingcontract.AppendReply(ctx, tx, "refund-offset-applied-"+id,
		accountingcontract.ActionRefundOffsetApplied, r.RefundReference, at, r)
}

func accountingMovements(st *store.Store, c clock.Clock, pack *countrypack.Pack) (*accounting.Service, error) {
	hasRule := func(kind string) bool {
		return slices.ContainsFunc(pack.Accounting.PostingRules, func(rule countrypack.PostingRule) bool {
			return rule.Kind == kind
		})
	}
	handlers := []accounting.MovementHandler{
		accounting.TouristRefundHandler(st, c, pack, publishRefusal, publishInstructionApplied),
		accounting.VerificationDepositHandler(st, c, pack, publishRefusal, publishInstructionApplied),
		accounting.AllocationHandler(),
		accounting.SetOffHandler(),
		accounting.RefundHandler(),
		accounting.RefundReversalHandler(),
		accounting.RefundAgencyOffsetHandler(),
		accounting.RefundInterestHandler(),
		accounting.ReallocationHandler(),
	}
	handlers = append(handlers, accounting.PlanHandlers()...)
	handlers = append(handlers, accounting.ImpairmentHandlers()...)
	handlers = append(handlers, accounting.ReceiptHandlers(st, c, pack, publishRefusal, publishInstructionApplied)...)
	handlers = append(handlers, accounting.ChargeHandlers(pack, c)...)
	handlers = append(handlers, accounting.AssessmentHandlers(pack, c)...)
	return accounting.NewService(hasRule, handlers...)
}

// Check ownership before routing other sources to the Filing handoff receiver.
// Problem reports, verification releases and reservations have no posting rule.
func accountingMessages(handoffs delivery.EventSender, service *accounting.Service,
	problems accounting.ProblemReceiver, holds accounting.Holds, refunds accounting.RefundReservations, plans accounting.PlanActivations,
) delivery.EventSender {
	route := paymentRoute{service: service, problems: problems, holds: holds, refunds: refunds, plans: plans}
	return delivery.EventSenderFunc(func(ctx context.Context, dest string, event delivery.Event) error {
		action, prefixed := strings.CutPrefix(event.Type, paymentcontract.TypePrefix)
		if _, ok := paymentcontract.Instructions()[event.Action]; ok && event.Source != paymentsmodule.Source {
			return accounting.ErrSourceNotAuthorised
		}
		if !prefixed {
			return handoffs.SendEvent(ctx, dest, event)
		}
		if action == paymentsmodule.ActionPaymentCleared {
			return service.ReceivePayment(ctx, event.Source, event.ID, event.Data)
		}
		in, err := accounting.ReadPaymentInstruction(event.Source, action, event.Data)
		if err != nil {
			return err
		}
		return route.deliver(ctx, event, action, in)
	})
}

type paymentRoute struct {
	service  *accounting.Service
	problems accounting.ProblemReceiver
	holds    accounting.Holds
	refunds  accounting.RefundReservations
	plans    accounting.PlanActivations
}

func (r paymentRoute) deliver(ctx context.Context, event delivery.Event, action string, in paymentcontract.Instruction) error {
	switch msg := in.(type) {
	case *paymentcontract.RefundReservationRequested:
		return r.refunds.Reserve(ctx, event.ID, msg)
	case *paymentcontract.RefundReservationReduced:
		return r.refunds.Reduce(ctx, event.ID, msg)
	case *paymentcontract.RefundInterestDue, *paymentcontract.RefundInterestDueV2:
		return r.refunds.CreditInterest(ctx, r.service, event.ID, event.Time, msg)
	case *paymentcontract.RefundAmount:
		_, err := r.refunds.Approve(ctx, r.service, event.ID, msg)
		return err
	case *paymentcontract.RefundDisbursed:
		return r.refunds.Disburse(ctx, r.service, event.ID, msg)
	case *paymentcontract.RefundAgencyOffset:
		return r.refunds.OffsetAgency(ctx, r.service, event.ID, msg)
	case *paymentcontract.Refund:
		return r.refunds.Return(ctx, r.service, event.ID, action, msg.RefundReference)
	case *paymentcontract.RefundHoldReleased:
		return r.holds.ReleaseRefund(ctx, event.ID, msg.CreditReference)
	case *paymentcontract.PlanActivated, *paymentcontract.PlanTerminated:
		return r.plans.Receive(ctx, r.service, event.ID, msg)
	case *paymentcontract.PaymentProblemReported:
		return r.problems.Receive(ctx, event.ID, msg)
	case *paymentcontract.TouristRefundPaid:
		return r.service.DispatchMovement(ctx, accounting.MovementInstruction{
			Source: event.Source, Kind: accounting.TouristRefundKind, EventID: event.ID, Payment: in,
		})
	case *paymentcontract.VerificationDepositPaid:
		return r.service.DispatchMovement(ctx, accounting.MovementInstruction{
			Source: event.Source, Kind: accounting.VerificationDepositKind, EventID: event.ID, Payment: in,
		})
	}
	return nil
}

// EnqueueSimulatedPayment adapts the shared sender envelope to the Payments outbox.
func EnqueueSimulatedPayment(ctx context.Context, st *store.Store, family string, event sender.Event) error {
	return paymentsmodule.EnqueueSimulated(ctx, st, family, paymentsmodule.Event(event))
}
