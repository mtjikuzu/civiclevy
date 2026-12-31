package payments

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// planDownPaymentOrderLines pins one order line for each covered liability
// whose share of the down payment is positive.
func planDownPaymentOrderLines(record planRecord) []orderLinePlan {
	lines := make([]orderLinePlan, 0, len(record.covers))
	for _, cover := range record.covers {
		if cover.DownPaymentMinor <= 0 {
			continue
		}
		lines = append(lines, orderLinePlan{
			LineNumber: len(lines) + 1, LiabilityReference: cover.LiabilityReference,
			AccountReference:      record.row.AccountReference,
			RegistrationReference: record.row.RegistrationReference,
			TaxType:               record.row.TaxType, Currency: record.row.Currency,
			AmountMinor: cover.DownPaymentMinor, DueDate: cover.DueDate,
		})
	}
	return lines
}

// planDownPaymentValidity computes the statutory day the down payment order
// starts and the last day it stays valid from the pack's down payment days.
func planDownPaymentValidity(pack *countrypack.Pack, now time.Time) (string, string, error) {
	if pack == nil {
		return "", "", fmt.Errorf("plan down payment validity: pack unavailable")
	}
	days := pack.Payments.Plans.DownPaymentDays
	if days < 1 {
		return "", "", fmt.Errorf("plan down payment validity: down payment days %d", days)
	}
	from := countrypack.StatutoryDay(pack, now)
	return from, countrypack.StatutoryDayPlus(pack, now, days), nil
}

func (s *PlanService) issueDownPaymentOrder(ctx context.Context, tx pgx.Tx,
	record planRecord, action planAction,
) error {
	lines := planDownPaymentOrderLines(record)
	if len(lines) == 0 {
		return fmt.Errorf("plan %s has a down payment without cover shares", record.row.Reference)
	}
	total, err := sumLineAmounts(lines)
	if err != nil {
		return err
	}
	if total != record.row.DownPaymentMinor {
		return fmt.Errorf("plan %s down payment shares total %d, want %d",
			record.row.Reference, total, record.row.DownPaymentMinor)
	}
	validFrom, validUntil, err := planDownPaymentValidity(s.pack, action.at)
	if err != nil {
		return err
	}
	number, err := nextPaymentOrderNumber(ctx, tx)
	if err != nil {
		return err
	}
	reference, err := buildPaymentOrderReference(s.pack, record.row.TaxType, number)
	if err != nil {
		return err
	}
	dueDates := make([]string, len(lines))
	for i, line := range lines {
		dueDates[i] = line.DueDate
	}
	row := storedPaymentOrder{
		Reference: reference, Kind: PaymentOrderKindComposed, State: PaymentOrderStateIssued,
		AccountReference:      record.row.AccountReference,
		RegistrationReference: record.row.RegistrationReference,
		TaxType:               record.row.TaxType, Currency: record.row.Currency,
		AmountMinor: total, OpenByComponent: []byte("{}"),
		DueDate: earliestOrderDay(dueDates), PlanReference: record.row.Reference,
		ValidFrom: validFrom, ValidUntil: validUntil,
		AccountRevision: 0, Revision: 1, CreatedAt: action.at, UpdatedAt: action.at,
	}
	if err := insertPaymentOrder(ctx, tx, row); err != nil {
		return err
	}
	if err := insertPaymentOrderLines(ctx, tx, reference, lines); err != nil {
		return err
	}
	storedLines, err := storedOrderLines(reference, lines)
	if err != nil {
		return err
	}
	row.Lines = storedLines
	view, err := row.view(s.pack.FractionalDigits)
	if err != nil {
		return err
	}
	return WriteHistory(ctx, tx, s.writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: reference, TargetKind: paymentOrderTargetKind,
			TargetRevision: row.Revision, Action: paymentOrderIssuedHistoryAction,
			Actor: action.actor.ID, Office: string(action.actor.Office),
			NextState: row.State, ChangedFields: paymentOrderChangedFields(row, lines),
			Purpose: paymentOrderPurpose, BasisReference: s.pack.Edition,
			Channel: channelForPaymentActor(action.actor), CorrelationReference: action.requestID,
		},
		After: view,
	})
}

func isPlanDownPaymentOrder(order storedPaymentOrder) bool {
	return order.Kind == PaymentOrderKindComposed && strings.TrimSpace(order.PlanReference) != ""
}

func allPaymentPartsAllocated(outcomes []storedPaymentPartOutcome) bool {
	if len(outcomes) == 0 {
		return false
	}
	for _, outcome := range outcomes {
		if outcome.State != PaymentPartStateAllocated {
			return false
		}
	}
	return true
}

type downPaymentActivation struct {
	order storedPaymentOrder
	row   storedPlan
}

func (c *PaymentOutcomeConsumer) activateDownPaymentPlan(ctx context.Context, tx pgx.Tx,
	paymentReference, eventID string, at time.Time,
) error {
	if c == nil || c.pack == nil || c.clock == nil {
		return domain.ErrUnavailable
	}
	activation, ready, err := c.downPaymentActivation(ctx, tx, paymentReference)
	if err != nil || !ready {
		return err
	}
	record, err := loadPlanRecord(ctx, tx, activation.row)
	if err != nil {
		return err
	}
	before, err := record.view()
	if err != nil {
		return err
	}
	after, err := planDownPaymentActivating(before, at)
	if err != nil {
		return err
	}
	updated := planUpdatedRow(activation.row, after, at)
	if err := updatePlanRow(ctx, tx, updated, before.Revision); err != nil {
		return err
	}
	if err := sendDownPaymentActivation(ctx, tx, activation.row.FractionalDigits, after, at); err != nil {
		return err
	}
	if err := writePlanDownPaymentActivationHistory(ctx, tx, audit.NewWriter(c.clock),
		before, after, eventID); err != nil {
		return err
	}
	return c.markDownPaymentOrderPaid(ctx, tx, activation.order, eventID, at)
}

func (c *PaymentOutcomeConsumer) downPaymentActivation(ctx context.Context, tx pgx.Tx,
	paymentReference string,
) (downPaymentActivation, bool, error) {
	payment, found, err := lockPaymentByReference(ctx, tx, paymentReference)
	if err != nil || !found || !downPaymentPaymentReady(payment) {
		return downPaymentActivation{}, false, err
	}
	order, found, err := lockPaymentOrderByReference(ctx, tx, payment.PaymentReference)
	if err != nil || !found || !downPaymentOrderReady(payment, order) {
		return downPaymentActivation{}, false, err
	}
	row, found, err := lockPlanByReference(ctx, tx, order.PlanReference)
	if err != nil || !found || row.State != PlanStateAwaitingDownPayment {
		return downPaymentActivation{}, false, err
	}
	return downPaymentActivation{order: order, row: row}, true, nil
}

func downPaymentPaymentReady(payment storedPayment) bool {
	return payment.State == PaymentStateCleared && payment.PaymentReference != "" &&
		allPaymentPartsAllocated(payment.Outcomes)
}

func downPaymentOrderReady(payment storedPayment, order storedPaymentOrder) bool {
	return isPlanDownPaymentOrder(order) && paymentOrderOpen(order.State) &&
		payment.AmountMinor == order.AmountMinor
}

func planDownPaymentActivating(before Plan, at time.Time) (Plan, error) {
	next, err := planStateTransition(before.State, planActionDownPaymentCleared)
	if err != nil {
		return Plan{}, err
	}
	after := before
	after.State = next
	after.RefusalReason = ""
	after.Revision++
	after.UpdatedAt = at
	return after, nil
}

func sendDownPaymentActivation(ctx context.Context, tx pgx.Tx, scale int,
	plan Plan, at time.Time,
) error {
	payload, err := planActivatedPayload(plan, scale)
	if err != nil {
		return err
	}
	_, err = AppendInstruction(ctx, tx, at, InstructionRequest{
		Message: PlanActivatedAction, Reference: plan.Reference, Payload: payload,
	})
	return err
}

func writePlanDownPaymentActivationHistory(ctx context.Context, tx pgx.Tx, writer *audit.Writer,
	before, after Plan, eventID string,
) error {
	return WriteHistory(ctx, tx, writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: after.Reference, TargetKind: planTargetKind,
			TargetRevision: after.Revision, PreviousRevision: before.Revision,
			Action: planActionDownPaymentCleared, Actor: accountingActor,
			Outcome: audit.OutcomeSuccess, PreviousState: before.State, NextState: after.State,
			ChangedFields: []string{planFieldState, planFieldRevision},
			Purpose:       planPurpose, Channel: audit.ChannelService,
			CorrelationReference: eventID, TaxpayerReference: after.TaxpayerReference,
		},
		Before: before, After: after,
	})
}

func (c *PaymentOutcomeConsumer) markDownPaymentOrderPaid(ctx context.Context, tx pgx.Tx,
	order storedPaymentOrder, eventID string, at time.Time,
) error {
	lines, err := loadPaymentOrderLines(ctx, tx, order.Reference)
	if err != nil {
		return err
	}
	order.Lines = lines
	before, err := order.view(c.pack.FractionalDigits)
	if err != nil {
		return err
	}
	order.State = PaymentOrderStatePaid
	order.Revision++
	order.UpdatedAt = at
	if err := updatePaymentOrderState(ctx, tx, order); err != nil {
		return err
	}
	after, err := order.view(c.pack.FractionalDigits)
	if err != nil {
		return err
	}
	return WriteHistory(ctx, tx, audit.NewWriter(c.clock), HistoryChange{
		Record: audit.HistoryRecord{
			Target: order.Reference, TargetKind: paymentOrderTargetKind,
			TargetRevision: after.Revision, PreviousRevision: before.Revision,
			Action: paymentOrderPaidHistoryAction, Actor: accountingActor,
			Outcome: audit.OutcomeSuccess, PreviousState: before.State, NextState: after.State,
			ChangedFields: []string{paymentOrderFieldState}, Purpose: paymentOrderPurpose,
			BasisReference: c.pack.Edition, Channel: audit.ChannelService,
			CorrelationReference: eventID,
		},
		Before: before, After: after,
	})
}
