package payments

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Payment cancellation action, pointers, reasons and details.
const (
	paymentCancelledAction          = "payment_cancelled"
	paymentFieldRevision            = "revision"
	paymentCancellationReasonPoint  = "/reason"
	paymentCancellationReasonCode   = "reason_required"
	paymentCancellationReasonNote   = "Supply a reason for cancelling the payment."
	paymentStatePointer             = "/state"
	paymentRolesPointer             = "/roles"
	paymentCancelRoleDetail         = "A payments officer role is required."
	paymentAlreadyClearedDetail     = "A cleared payment cannot be cancelled; report it as a problem instead."
	paymentInvalidCancelStateDetail = "Only a received payment can be cancelled."
)

// PaymentCancellationRequest is the command to cancel one received payment.
type PaymentCancellationRequest struct {
	Reason string `json:"reason"`
}

func paymentCancellationReason(raw string) (string, *api.FieldError) {
	reason := strings.TrimSpace(raw)
	if reason == "" {
		return "", &api.FieldError{
			Pointer: paymentCancellationReasonPoint,
			Reason:  paymentCancellationReasonCode,
			Detail:  paymentCancellationReasonNote,
		}
	}
	return reason, nil
}

func canCancelPayment(actor auth.Principal) bool {
	return actor.ID != "" && actor.HasRole(auth.Role(RolePaymentsOfficer))
}

func paymentCancelStateError(state string) error {
	switch state {
	case PaymentStateReceived:
		return nil
	case PaymentStateCleared:
		return domain.NewConflict(domain.ReasonPaymentAlreadyCleared,
			paymentStatePointer, paymentAlreadyClearedDetail)
	default:
		return domain.NewConflict(domain.ReasonInvalidState,
			paymentStatePointer, paymentInvalidCancelStateDetail)
	}
}

type paymentCancelCommand struct {
	actor       auth.Principal
	requestID   string
	reference   string
	reason      string
	at          time.Time
	packVersion string
}

// Cancel moves a received payment to cancelled and records the reason in its
// history. A cleared payment is refused and nothing is sent to the ledger.
func (s *PaymentService) Cancel(ctx context.Context, actor auth.Principal,
	requestID, reference string, req PaymentCancellationRequest,
) (Payment, error) {
	if err := s.available(); err != nil {
		return Payment{}, err
	}
	if !canCancelPayment(actor) {
		return Payment{}, domain.NewForbidden(domain.ReasonRoleMissing,
			paymentRolesPointer, paymentCancelRoleDetail)
	}
	reason, issue := paymentCancellationReason(req.Reason)
	if issue != nil {
		return Payment{}, newFieldValidationError(*issue)
	}
	reference = strings.TrimSpace(reference)
	if reference == "" {
		return Payment{}, domain.ErrNotFound
	}
	command := paymentCancelCommand{
		actor: actor, requestID: requestID, reference: reference,
		reason: reason, at: s.clock.Now().UTC().Truncate(time.Microsecond),
	}
	var result Payment
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return s.cancelPaymentTx(ctx, tx, &command, &result)
	})
	if err != nil {
		return Payment{}, err
	}
	return result, nil
}

func (s *PaymentService) cancelPaymentTx(ctx context.Context, tx pgx.Tx,
	command *paymentCancelCommand, result *Payment,
) error {
	row, found, err := lockPaymentByReference(ctx, tx, command.reference)
	if err != nil {
		return err
	}
	if !found {
		return domain.ErrNotFound
	}
	if err := paymentCancelStateError(row.State); err != nil {
		return err
	}
	before, err := paymentView(row)
	if err != nil {
		return err
	}
	command.packVersion = row.PackVersion
	row.State = PaymentStateCancelled
	row.Revision++
	row.UpdatedAt = command.at
	if err := updatePaymentState(ctx, tx, row); err != nil {
		return err
	}
	after := before
	after.State = row.State
	after.Revision = row.Revision
	after.UpdatedAt = row.UpdatedAt
	*result = after
	return s.writeCancellationHistory(ctx, tx, *command, row, before, after)
}

func (s *PaymentService) writeCancellationHistory(ctx context.Context, tx pgx.Tx,
	command paymentCancelCommand, row storedPayment, before, after Payment,
) error {
	return WriteHistory(ctx, tx, s.writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: row.Reference, TargetKind: paymentTargetKind,
			TargetRevision: row.Revision, PreviousRevision: before.Revision,
			Action: paymentCancelledAction,
			Actor:  command.actor.ID, Office: string(command.actor.Office),
			Outcome:       audit.OutcomeSuccess,
			PreviousState: before.State, NextState: after.State,
			ChangedFields: []string{paymentFieldState, paymentFieldRevision},
			Reason:        command.reason,
			Purpose:       paymentPurpose, BasisReference: command.packVersion,
			Channel:              channelForPaymentActor(command.actor),
			CorrelationReference: command.requestID,
		},
		Before: before, After: after,
	})
}
