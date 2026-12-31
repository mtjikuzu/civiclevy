package payments

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const (
	paymentProblemClosedAction = "payment_problem_closed"

	paymentProblemClosedSchema = "PaymentProblemClosed"
	paymentOutcomeEventMissing = "payment outcome missing its event subject"
)

type problemClosedEvent struct {
	PaymentReference string
	ProblemReference string
	Outcome          string
}

type problemClosedPayload struct {
	domain.PayloadSchema
	PaymentReference string `json:"payment_reference"`
	ProblemReference string `json:"problem_reference"`
	Outcome          string `json:"outcome"`
}

func decodeProblemClosed(event delivery.Event) (problemClosedEvent, error) {
	var payload problemClosedPayload
	if err := json.Unmarshal(event.Data, &payload); err != nil {
		return problemClosedEvent{}, fmt.Errorf("%w: decode payment_problem_closed: %w",
			domain.ErrMalformedPayload, err)
	}
	if err := checkAnswerSchema(payload.SchemaID, payload.SchemaVersion, paymentProblemClosedSchema); err != nil {
		return problemClosedEvent{}, err
	}
	reference := strings.TrimSpace(payload.PaymentReference)
	outcome := strings.TrimSpace(payload.Outcome)
	if reference == "" || reference != event.Subject ||
		strings.TrimSpace(payload.ProblemReference) == "" ||
		(outcome != paymentProblemOutcomeNoReversal && outcome != paymentProblemOutcomeReversed) {
		return problemClosedEvent{}, malformed("%s: payment_problem_closed", paymentOutcomeEventMissing)
	}
	return problemClosedEvent{
		PaymentReference: reference,
		ProblemReference: strings.TrimSpace(payload.ProblemReference),
		Outcome:          outcome,
	}, nil
}

func serviceProblemActor() auth.Principal {
	return auth.Principal{ID: domain.PrincipalID(Source), Roles: []auth.Role{auth.RoleService}}
}

func markOutcomeReversed(ctx context.Context, tx pgx.Tx, reference, journal string,
	at time.Time,
) error {
	_, err := tx.Exec(ctx, `UPDATE payments.payment_part_outcome
		SET reversed_at = $2, reversal_journal = COALESCE(reversal_journal, $3),
		    updated_at = $4, revision = revision + 1
		WHERE reference = $1 AND reversed_at IS NULL`, reference, at, journal, at)
	if err != nil {
		return fmt.Errorf("mark payment part %s reversed: %w", reference, err)
	}
	return nil
}

func allPaymentPartsReversed(ctx context.Context, tx pgx.Tx, payment string) (bool, error) {
	var all bool
	err := tx.QueryRow(ctx, `SELECT
		EXISTS(SELECT 1 FROM payments.payment_part_outcome WHERE payment_reference = $1)
		AND NOT EXISTS (SELECT 1 FROM payments.payment_part_outcome
			WHERE payment_reference = $1 AND reversed_at IS NULL)`, payment).Scan(&all)
	return all, err
}

func paymentHasReversedPart(ctx context.Context, tx pgx.Tx, payment string) (bool, error) {
	var reversed bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM payments.payment_part_outcome
		WHERE payment_reference = $1 AND reversed_at IS NOT NULL)`, payment).Scan(&reversed)
	return reversed, err
}

func (c *PaymentOutcomeConsumer) recordProblemReportState(ctx context.Context, tx pgx.Tx,
	partReference, desired string, command problemReportCommand, at time.Time,
) (storedPaymentProblemReport, bool, error) {
	report, found, err := lockProblemReportByPart(ctx, tx, partReference)
	if err != nil || !found {
		return storedPaymentProblemReport{}, false, err
	}
	next, changed, err := problemReportNextState(report.State, desired)
	if err != nil || !changed {
		return report, true, err
	}
	updated, err := updateProblemReportState(ctx, tx, report, next, at)
	if err != nil {
		return storedPaymentProblemReport{}, true, err
	}
	action := paymentProblemClosedHistory
	if desired == paymentProblemStateReversed {
		action = paymentProblemReversedHistory
	}
	if err := writeProblemReportHistory(ctx, tx, c.writer, command,
		action, report.State, updated); err != nil {
		return storedPaymentProblemReport{}, true, err
	}
	return updated, true, nil
}

func (c *PaymentOutcomeConsumer) consumeProblemClosed(ctx context.Context,
	event delivery.Event, now time.Time,
) error {
	data, err := decodeProblemClosed(event)
	if err != nil {
		return err
	}
	return c.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return c.applyProblemClosed(ctx, tx, event.ID, data, now)
	})
}

func checkPaymentReversible(row storedPayment) error {
	if row.State == PaymentStateReversed {
		return nil
	}
	if row.State != PaymentStateCleared && row.State != PaymentStateReturnReported {
		return malformed("payment %s is not cleared and cannot be reversed", row.Reference)
	}
	return nil
}

func (c *PaymentOutcomeConsumer) applyPaymentReversed(ctx context.Context, tx pgx.Tx,
	eventID string, data paymentReversedEvent, at time.Time,
) error {
	outcome, found, err := lockPartOutcomeByReference(ctx, tx, data.PaymentReference)
	if err != nil {
		return err
	}
	paymentReference := data.PaymentReference
	if found {
		paymentReference = outcome.PaymentReference
	}
	paymentRow, paymentFound, err := lockPaymentByReference(ctx, tx, paymentReference)
	if err != nil || !paymentFound {
		return err
	}
	if err := checkPaymentReversible(paymentRow); err != nil {
		return err
	}
	if paymentRow.State == PaymentStateReversed || !found {
		return nil
	}
	if err := markOutcomeReversed(ctx, tx, outcome.Reference, data.JournalReference, at); err != nil {
		return err
	}
	command := problemReportCommand{
		actor: serviceProblemActor(), requestID: eventID, now: at,
		problem: paymentcontract.Problem{Class: data.Class, SourceParty: PaymentProblemSourceTaxpayer},
	}
	report, hasReport, err := c.recordProblemReportState(ctx, tx,
		outcome.Reference, paymentProblemStateReversed, command, at)
	if err != nil {
		return err
	}
	if hasReport {
		command.problem = paymentcontract.Problem{Class: report.Class, SourceParty: report.SourceParty}
	}
	return c.finishPaymentReversal(ctx, tx, paymentRow, command, at)
}

func (c *PaymentOutcomeConsumer) finishPaymentReversal(ctx context.Context, tx pgx.Tx,
	paymentRow storedPayment, command problemReportCommand, at time.Time,
) error {
	all, err := allPaymentPartsReversed(ctx, tx, paymentRow.Reference)
	if err != nil || !all || paymentRow.State == PaymentStateReversed {
		return err
	}
	if paymentRow.State != PaymentStateReturnReported && paymentRow.State != PaymentStateCleared {
		return nil
	}
	before, err := paymentView(paymentRow)
	if err != nil {
		return err
	}
	reversedOn := countrypack.StatutoryDay(c.pack, at)
	if err := markPaymentReversed(ctx, tx, paymentRow, reversedOn, at); err != nil {
		return err
	}
	paymentRow.State = PaymentStateReversed
	paymentRow.Revision++
	paymentRow.UpdatedAt = at
	after, err := paymentView(paymentRow)
	if err != nil {
		return err
	}
	if err := reopenPaymentOrders(ctx, tx, c.writer, c.pack, command,
		paymentRow.PaymentReference); err != nil {
		return err
	}
	if err := writePaymentReturnHistory(ctx, tx, c.writer, paymentReturnHistory{
		command: command, action: paymentReversedHistoryAction,
		row: paymentRow, before: before, after: after,
	}); err != nil {
		return err
	}
	owner, err := c.returnNoticeOwner(ctx, tx, paymentRow)
	if err != nil {
		return err
	}
	return publishPaymentReturnNotified(ctx, tx, paymentRow, command.problem, owner, at)
}

func (c *PaymentOutcomeConsumer) returnNoticeOwner(ctx context.Context, tx pgx.Tx,
	payment storedPayment,
) (returnNoticeOwner, error) {
	order, hasOrder, err := loadPaymentReceiptOrder(ctx, tx, payment.PaymentReference)
	if err != nil {
		return returnNoticeOwner{}, err
	}
	registration, account := receiptOwnerReferences(payment, order, hasOrder)
	if registration == "" {
		return returnNoticeOwner{}, nil
	}
	taxpayer, known := paymentReceiptIssuer{taxpayers: c.taxpayers}.receiptTaxpayer(ctx, registration)
	if !known {
		return returnNoticeOwner{}, nil
	}
	return returnNoticeOwner{taxpayer: taxpayer, registration: registration, account: account}, nil
}

func (c *PaymentOutcomeConsumer) applyProblemClosed(ctx context.Context, tx pgx.Tx,
	eventID string, data problemClosedEvent, at time.Time,
) error {
	outcome, found, err := lockPartOutcomeByReference(ctx, tx, data.PaymentReference)
	if err != nil || !found {
		return err
	}
	paymentRow, found, err := lockPaymentByReference(ctx, tx, outcome.PaymentReference)
	if err != nil || !found {
		return err
	}
	command := problemReportCommand{
		actor: serviceProblemActor(), requestID: eventID, now: at,
		problem: paymentcontract.Problem{Class: PaymentProblemClassDishonoured, SourceParty: PaymentProblemSourceTaxpayer},
	}
	if _, _, err := c.recordProblemReportState(ctx, tx,
		outcome.Reference, paymentProblemStateClosed, command, at); err != nil {
		return err
	}
	if data.Outcome != paymentProblemOutcomeNoReversal ||
		paymentRow.State != PaymentStateReturnReported {
		return nil
	}
	return c.clearAfterNoReversal(ctx, tx, paymentRow, command, at)
}

func (c *PaymentOutcomeConsumer) clearAfterNoReversal(ctx context.Context, tx pgx.Tx,
	paymentRow storedPayment, command problemReportCommand, at time.Time,
) error {
	reversed, err := paymentHasReversedPart(ctx, tx, paymentRow.Reference)
	if err != nil || reversed {
		return err
	}
	open, err := countOpenProblemReports(ctx, tx, paymentRow.Reference)
	if err != nil || open > 0 {
		return err
	}
	before, err := paymentView(paymentRow)
	if err != nil {
		return err
	}
	paymentRow.State = PaymentStateCleared
	paymentRow.Revision++
	paymentRow.UpdatedAt = at
	if err := updatePaymentState(ctx, tx, paymentRow); err != nil {
		return err
	}
	after, err := paymentView(paymentRow)
	if err != nil {
		return err
	}
	return writePaymentReturnHistory(ctx, tx, c.writer, paymentReturnHistory{
		command: command, action: paymentReturnClearedAction,
		row: paymentRow, before: before, after: after,
	})
}
