package payments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

// Payment problem report states, identifiers and stable field reasons.
const (
	PaymentProblemClassDishonoured = "dishonoured"
	PaymentProblemSourceTaxpayer   = "taxpayer"

	paymentProblemStateReported = "reported"
	paymentProblemStateReversed = "reversed"
	paymentProblemStateClosed   = "closed"

	paymentProblemTable               = "payments.payment_problem_report"
	paymentProblemTargetKind          = "payment_problem_report"
	paymentProblemReportedAction      = "payment_problem_reported"
	paymentProblemReversedHistory     = "payment_problem_reversed"
	paymentProblemClosedHistory       = "payment_problem_closed"
	paymentProblemReportedSchema      = "PaymentProblemReported"
	paymentProblemNotClearedDetail    = "Only a cleared payment can be reported as a problem."
	paymentProblemRoleDetail          = "A role with manage_payments is required."
	paymentProblemClassDetail         = "Choose dishonoured, unclaimed, written_back or fraudulent."
	paymentProblemSourcePartyDetail   = "Identify the taxpayer or authority as the source party."
	paymentProblemClassPointer        = "/class"
	paymentProblemSourcePartyPointer  = "/source_party"
	paymentProblemClassUnknown        = "class_unknown"
	paymentProblemSourcePartyRequired = "source_party_required"
	paymentReturnNotifiedEventPrefix  = "payment-return-notified:"

	paymentProblemReportColumns = `payment_reference, part_reference, part_number,
		class, source_party, state, revision, created_at, updated_at`
)

const (
	paymentProblemOutcomeNoReversal = "no_reversal"
	paymentProblemOutcomeReversed   = "reversed"
)

// PaymentProblemReportRequest reports a problem against a cleared payment.
type PaymentProblemReportRequest struct {
	Class       string `json:"class"`
	SourceParty string `json:"source_party"`
}

// storedPaymentProblemReport is one stored report for a cleared part.
type storedPaymentProblemReport struct {
	PaymentReference string
	PartReference    string
	PartNumber       int
	Class            string
	SourceParty      string
	State            string
	Revision         int
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

type problemReportCommand struct {
	actor                  auth.Principal
	requestID              string
	jobRun                 string
	now                    time.Time
	problem                paymentcontract.Problem
	statementLineReference string
}

func normalizePaymentProblemRequest(req PaymentProblemReportRequest) PaymentProblemReportRequest {
	req.Class = strings.TrimSpace(req.Class)
	req.SourceParty = strings.TrimSpace(req.SourceParty)
	return req
}

func validatePaymentProblemRequest(req PaymentProblemReportRequest) []api.FieldError {
	problem := paymentcontract.Problem{Class: req.Class, SourceParty: req.SourceParty}
	issues := problem.Issues()
	out := make([]api.FieldError, 0, len(issues))
	for _, issue := range issues {
		detail := paymentProblemIssueDetail(issue)
		out = append(out, api.FieldError{Pointer: issue.Pointer, Reason: issue.Reason, Detail: detail})
	}
	return out
}

func paymentProblemIssueDetail(issue paymentcontract.Issue) string {
	if issue.Pointer == paymentProblemSourcePartyPointer {
		return paymentProblemSourcePartyDetail
	}
	return paymentProblemClassDetail
}

func paymentNotClearedError() error {
	return domain.NewConflict(domain.ReasonPaymentNotCleared, paymentStatePointer,
		paymentProblemNotClearedDetail)
}

func problemReportNextState(current, desired string) (string, bool, error) {
	if current == desired {
		return current, false, nil
	}
	switch {
	case current == paymentProblemStateReported && desired == paymentProblemStateReversed:
		return desired, true, nil
	case current == paymentProblemStateReported && desired == paymentProblemStateClosed:
		return desired, true, nil
	case current == paymentProblemStateReversed && desired == paymentProblemStateClosed:
		return desired, true, nil
	case current == paymentProblemStateClosed && desired == paymentProblemStateReversed:
		return current, false, nil
	default:
		return current, false, fmt.Errorf("%w: problem report cannot move from %q to %q",
			domain.ErrMalformedPayload, current, desired)
	}
}

func scanProblemReport(scanner rowScanner) (storedPaymentProblemReport, error) {
	var out storedPaymentProblemReport
	err := scanner.Scan(&out.PaymentReference, &out.PartReference, &out.PartNumber,
		&out.Class, &out.SourceParty, &out.State, &out.Revision, &out.CreatedAt, &out.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return storedPaymentProblemReport{}, domain.ErrNotFound
	}
	if err != nil {
		return storedPaymentProblemReport{}, err
	}
	out.CreatedAt = out.CreatedAt.UTC()
	out.UpdatedAt = out.UpdatedAt.UTC()
	return out, nil
}

func lockProblemReportByPart(ctx context.Context, tx pgx.Tx,
	partReference string,
) (storedPaymentProblemReport, bool, error) {
	row, err := scanProblemReport(tx.QueryRow(ctx, `SELECT `+paymentProblemReportColumns+`
		FROM `+paymentProblemTable+` WHERE part_reference = $1 FOR UPDATE`, partReference))
	if errors.Is(err, domain.ErrNotFound) {
		return storedPaymentProblemReport{}, false, nil
	}
	if err != nil {
		return storedPaymentProblemReport{}, false, err
	}
	return row, true, nil
}

func countOpenProblemReports(ctx context.Context, tx pgx.Tx, payment string) (int, error) {
	var count int
	err := tx.QueryRow(ctx, `SELECT count(*) FROM `+paymentProblemTable+`
		WHERE payment_reference = $1 AND state <> $2`,
		payment, paymentProblemStateClosed).Scan(&count)
	return count, err
}

func insertProblemReport(ctx context.Context, tx pgx.Tx,
	report storedPaymentProblemReport,
) (bool, error) {
	tag, err := tx.Exec(ctx, `INSERT INTO `+paymentProblemTable+`
		(payment_reference, part_reference, part_number, class, source_party,
		 state, revision, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		ON CONFLICT (payment_reference, part_number) DO NOTHING`,
		report.PaymentReference, report.PartReference, report.PartNumber,
		report.Class, report.SourceParty, report.State, report.Revision,
		report.CreatedAt, report.UpdatedAt)
	if err != nil {
		return false, fmt.Errorf("insert payment problem report %s: %w", report.PartReference, err)
	}
	return tag.RowsAffected() == 1, nil
}

func updateProblemReportState(ctx context.Context, tx pgx.Tx,
	existing storedPaymentProblemReport, desired string, at time.Time,
) (storedPaymentProblemReport, error) {
	updated, err := scanProblemReport(tx.QueryRow(ctx, `UPDATE `+paymentProblemTable+`
		SET state = $3, revision = $4, updated_at = $5
		WHERE part_reference = $1 AND revision = $2
		RETURNING `+paymentProblemReportColumns,
		existing.PartReference, existing.Revision, desired, existing.Revision+1, at))
	if errors.Is(err, domain.ErrNotFound) {
		return storedPaymentProblemReport{}, domain.ErrConflict
	}
	return updated, err
}

func newProblemReport(payment string, outcome storedPaymentPartOutcome,
	problem paymentcontract.Problem, at time.Time,
) storedPaymentProblemReport {
	return storedPaymentProblemReport{
		PaymentReference: payment, PartReference: outcome.Reference,
		PartNumber: outcome.PartNumber, Class: problem.Class,
		SourceParty: problem.SourceParty, State: paymentProblemStateReported,
		Revision: 1, CreatedAt: at, UpdatedAt: at,
	}
}

func problemReportPayload(partReference, class, sourceParty, lineReference string) *paymentcontract.PaymentProblemReported {
	payload := &paymentcontract.PaymentProblemReported{
		PaymentReference: partReference,
		Problem:          paymentcontract.Problem{Class: class, SourceParty: sourceParty},
	}
	*payload.Marker() = domain.VersionOne(paymentProblemReportedSchema)
	if line := strings.TrimSpace(lineReference); line != "" {
		payload.StatementLineReference = line
		*payload.Marker() = domain.PayloadSchema{SchemaID: paymentProblemReportedSchema, SchemaVersion: 2}
	}
	return payload
}

func writeProblemReportHistory(ctx context.Context, tx pgx.Tx, writer *audit.Writer,
	command problemReportCommand, action, previous string,
	report storedPaymentProblemReport,
) error {
	return WriteHistory(ctx, tx, writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: report.PartReference, TargetKind: paymentProblemTargetKind,
			TargetRevision: report.Revision, PreviousRevision: report.Revision - 1,
			Action: action, Actor: command.actor.ID, Office: string(command.actor.Office),
			Outcome: audit.OutcomeSuccess, PreviousState: previous, NextState: report.State,
			ChangedFields: []string{paymentFieldState},
			Purpose:       paymentPurpose, BasisReference: Source,
			Channel:              channelForPaymentActor(command.actor),
			CorrelationReference: command.requestID,
		},
		After: report, JobRun: command.jobRun,
	})
}

type paymentReturnHistory struct {
	command problemReportCommand
	action  string
	row     storedPayment
	before  Payment
	after   Payment
}

// writePaymentReturnHistory records one payment return transition.
func writePaymentReturnHistory(ctx context.Context, tx pgx.Tx, writer *audit.Writer,
	change paymentReturnHistory,
) error {
	fields := []string{paymentFieldState}
	if change.action == paymentReversedHistoryAction {
		fields = append(fields, paymentReceiptReversedField)
	}
	return WriteHistory(ctx, tx, writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: change.row.Reference, TargetKind: paymentTargetKind,
			TargetRevision: change.row.Revision, PreviousRevision: change.before.Revision,
			Action: change.action, Actor: change.command.actor.ID,
			Office:  string(change.command.actor.Office),
			Outcome: audit.OutcomeSuccess, PreviousState: change.before.State,
			NextState:     change.after.State,
			ChangedFields: fields,
			Purpose:       paymentPurpose, BasisReference: change.row.PackVersion,
			Channel:              channelForPaymentActor(change.command.actor),
			CorrelationReference: change.command.requestID,
		},
		Before: change.before, After: change.after, JobRun: change.command.jobRun,
	})
}

// reportPaymentProblemTx creates one report per cleared part, sends one
// payment_problem_reported for each part and moves the payment to
// return_reported. The caller holds the payment row lock.
func reportPaymentProblemTx(ctx context.Context, tx pgx.Tx, writer *audit.Writer,
	command problemReportCommand, row storedPayment,
) (Payment, error) {
	if row.State != PaymentStateCleared {
		return Payment{}, paymentNotClearedError()
	}
	before, err := paymentView(row)
	if err != nil {
		return Payment{}, err
	}
	for _, outcome := range row.Outcomes {
		report := newProblemReport(row.Reference, outcome, command.problem, command.now)
		created, err := insertProblemReport(ctx, tx, report)
		if err != nil {
			return Payment{}, err
		}
		if created {
			if err := writeProblemReportHistory(ctx, tx, writer, command,
				paymentProblemReportedAction, "", report); err != nil {
				return Payment{}, err
			}
		}
		payload := problemReportPayload(outcome.Reference,
			command.problem.Class, command.problem.SourceParty, command.statementLineReference)
		if _, err := AppendInstruction(ctx, tx, command.now, InstructionRequest{
			Message: paymentProblemReportedAction, Reference: outcome.Reference,
			Payload: payload,
		}); err != nil {
			return Payment{}, err
		}
	}
	row.State = PaymentStateReturnReported
	row.Revision++
	row.UpdatedAt = command.now
	if err := updatePaymentState(ctx, tx, row); err != nil {
		return Payment{}, err
	}
	after, err := paymentView(row)
	if err != nil {
		return Payment{}, err
	}
	err = writePaymentReturnHistory(ctx, tx, writer, paymentReturnHistory{
		command: command, action: paymentReturnReportedAction,
		row: row, before: before, after: after,
	})
	return after, err
}

// ReportProblem records a problem report made by an officer with manage_payments.
func (s *PaymentService) ReportProblem(ctx context.Context, actor auth.Principal,
	requestID, reference string, req PaymentProblemReportRequest,
) (Payment, error) {
	if err := s.available(); err != nil {
		return Payment{}, err
	}
	if !hasManagePaymentsRole(actor, s.pack) {
		return Payment{}, domain.NewForbidden(domain.ReasonRoleMissing,
			paymentRolesPointer, paymentProblemRoleDetail)
	}
	req = normalizePaymentProblemRequest(req)
	if issues := validatePaymentProblemRequest(req); len(issues) > 0 {
		return Payment{}, newFieldValidationError(issues...)
	}
	reference = strings.TrimSpace(reference)
	if reference == "" {
		return Payment{}, domain.ErrNotFound
	}
	now := s.clock.Now().UTC().Truncate(time.Microsecond)
	command := problemReportCommand{
		actor: actor, requestID: requestID, now: now,
		problem: paymentcontract.Problem{Class: req.Class, SourceParty: req.SourceParty},
	}
	var result Payment
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		row, found, err := lockPaymentByReference(ctx, tx, reference)
		if err != nil {
			return err
		}
		if !found {
			return domain.ErrNotFound
		}
		result, err = reportPaymentProblemTx(ctx, tx, s.writer, command, row)
		return err
	})
	if err != nil {
		return Payment{}, err
	}
	return result, nil
}

// reportReturnedPayment moves a cleared payment reached by a returned entry to
// return_reported. A payment already reported or reversed is unchanged.
func (s *PaymentService) reportReturnedPayment(ctx context.Context, tx pgx.Tx,
	command problemReportCommand, row storedPayment,
) error {
	if row.State != PaymentStateCleared {
		return nil
	}
	_, err := reportPaymentProblemTx(ctx, tx, s.writer, command, row)
	return err
}

func reopenOrderFromStoredFact(ctx context.Context, tx pgx.Tx, order storedPaymentOrder,
	pack *countrypack.Pack, at time.Time,
) (storedPaymentOrder, bool, error) {
	if order.LiabilityReference == "" {
		return order, false, nil
	}
	fact, found, err := loadOrderLiabilityFact(ctx, tx, order.LiabilityReference)
	if err != nil || !found {
		return order, false, err
	}
	amountMinor, err := sumOpenComponents(fact.OpenByComponent, pack.FractionalDigits)
	if err != nil {
		return order, false, err
	}
	return reopenedOrderFromSettlementFact(order, fact, amountMinor, at)
}

func reopenPaymentOrders(ctx context.Context, tx pgx.Tx, writer *audit.Writer,
	pack *countrypack.Pack, command problemReportCommand, orderReference string,
) error {
	if strings.TrimSpace(orderReference) == "" {
		return nil
	}
	order, found, err := lockPaymentOrderByReference(ctx, tx, orderReference)
	if err != nil || !found {
		return err
	}
	if order.State != PaymentOrderStatePaid && order.State != PaymentOrderStatePartPaid {
		return nil
	}
	before := order.State
	order, appliedFact, err := reopenOrderFromStoredFact(ctx, tx, order, pack, command.now)
	if err != nil {
		return err
	}
	if appliedFact {
		if err := updatePaymentOrderRow(ctx, tx, order); err != nil {
			return err
		}
	} else {
		order.State = PaymentOrderStateIssued
		order.Revision++
		order.UpdatedAt = command.now
		if err := updatePaymentOrderState(ctx, tx, order); err != nil {
			return err
		}
	}
	return WriteHistory(ctx, tx, writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: order.Reference, TargetKind: paymentOrderTargetKind,
			TargetRevision: order.Revision, PreviousRevision: order.Revision - 1,
			Action: paymentOrderReopenedAction, Actor: command.actor.ID,
			Office: string(command.actor.Office), Outcome: audit.OutcomeSuccess,
			PreviousState: before, NextState: order.State,
			ChangedFields: []string{paymentOrderFieldState},
			Purpose:       paymentOrderPurpose, BasisReference: Source,
			Channel:              channelForPaymentActor(command.actor),
			CorrelationReference: command.requestID,
		},
		JobRun: command.jobRun,
	})
}

type returnNoticeOwner struct {
	taxpayer, registration, account string
}

func publishPaymentReturnNotified(ctx context.Context, tx pgx.Tx, payment storedPayment,
	problem paymentcontract.Problem, owner returnNoticeOwner, at time.Time,
) error {
	eventID := paymentReturnNotifiedEventPrefix + payment.Reference
	payload := PaymentReturnNotified{
		SchemaID: SchemaPaymentReturnNotified, SchemaVersion: 1,
		PaymentReference: payment.Reference, Class: problem.Class,
		SourceParty: problem.SourceParty, TaxpayerReference: owner.taxpayer,
		RegistrationReference: owner.registration, AccountReference: owner.account,
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode payment return notice: %w", err)
	}
	return appendPaymentEvent(ctx, tx, Event{
		ID: eventID, Type: PaymentReturnNotifiedType,
		Subject: payment.Reference, Time: at.UTC(), Data: data,
	}, 0)
}
