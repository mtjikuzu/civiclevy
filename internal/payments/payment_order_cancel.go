package payments

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

// Payment order cancellation route, pointers and reasons.
const (
	PaymentOrderCancellationPath = "/api/v1/payment-orders/{order}/cancellation"

	orderReasonPointer        = "/reason"
	reasonOrderReasonRequired = "reason_required"
)

var paymentOrderCancelAccess = httproute.Access{
	Roles:             []string{string(auth.RoleApplicant)},
	Ownership:         "owner",
	Office:            accessNone,
	RequiresPrincipal: true,
	Description:       "The taxpayer owner may cancel one issued payment order. A caller without an applicant role receives 403 role_missing, an order owned by another taxpayer receives 403 owner_only, a closed order receives 409 order_closed at /state, and a missing or blank reason answers 422 reason_required at /reason.",
}

// CancelPaymentOrderRequest records the owner's reason for cancelling an order.
type CancelPaymentOrderRequest struct {
	Reason string `json:"reason"`
}

type cancelOrderCommand struct {
	actor     auth.Principal
	requestID string
	reference string
	reason    string
	at        time.Time
}

func cancelOrderRole(principal auth.Principal) error {
	if principal.ID == "" || !principal.HasRole(auth.RoleApplicant) {
		return domain.NewForbidden(domain.ReasonRoleMissing, "/roles", paymentRoleRequiredDetail)
	}
	return nil
}

func validateCancelPaymentOrderRequest(req CancelPaymentOrderRequest) []api.FieldError {
	if req.Reason == "" {
		return []api.FieldError{{
			Pointer: orderReasonPointer, Reason: reasonOrderReasonRequired,
			Detail: "Supply a reason for the cancellation.",
		}}
	}
	return nil
}

func (h paymentOrderHandler) handleCancel(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	var req CancelPaymentOrderRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		writePaymentOrderError(w, r, err)
		return
	}
	order, err := h.cancelOrder(r.Context(), principal, api.RequestID(r.Context()),
		r.PathValue("order"), req)
	if err != nil {
		writePaymentOrderError(w, r, err)
		return
	}
	writePayoutJSON(w, http.StatusOK, order)
}

func (h paymentOrderHandler) cancelOrder(ctx context.Context, actor auth.Principal,
	requestID, reference string, req CancelPaymentOrderRequest,
) (PaymentOrder, error) {
	if err := h.available(); err != nil {
		return PaymentOrder{}, err
	}
	if h.writer == nil {
		return PaymentOrder{}, domain.ErrUnavailable
	}
	if err := cancelOrderRole(actor); err != nil {
		return PaymentOrder{}, err
	}
	req.Reason = strings.TrimSpace(req.Reason)
	if issues := validateCancelPaymentOrderRequest(req); len(issues) > 0 {
		return PaymentOrder{}, newPaymentOrderValidationError(issues...)
	}
	reference = strings.TrimSpace(reference)
	if reference == "" {
		return PaymentOrder{}, domain.ErrNotFound
	}
	command := cancelOrderCommand{
		actor: actor, requestID: requestID, reference: reference,
		reason: req.Reason, at: h.clock.Now().UTC(),
	}
	var view PaymentOrder
	err := h.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return h.cancelOrderTx(ctx, tx, command, &view)
	})
	if err != nil {
		return PaymentOrder{}, err
	}
	return view, nil
}

func (h paymentOrderHandler) cancelOrderTx(ctx context.Context, tx pgx.Tx,
	command cancelOrderCommand, view *PaymentOrder,
) error {
	row, found, err := lockPaymentOrderByReference(ctx, tx, command.reference)
	if err != nil {
		return err
	}
	if !found {
		return domain.ErrNotFound
	}
	lines, err := loadPaymentOrderLines(ctx, tx, row.Reference)
	if err != nil {
		return err
	}
	row.Lines = lines
	if err := h.authorizeOrderOwner(ctx, command.actor, row); err != nil {
		return err
	}
	if !paymentOrderCanMove(row.State, PaymentOrderStateCancelled) {
		return domain.NewConflict(domain.ReasonOrderClosed, orderStatePointer,
			"The payment order is closed.")
	}
	before, err := row.view(h.pack.FractionalDigits)
	if err != nil {
		return err
	}
	row.State = PaymentOrderStateCancelled
	row.Revision++
	row.UpdatedAt = command.at
	if err := updatePaymentOrderState(ctx, tx, row); err != nil {
		return err
	}
	after, err := row.view(h.pack.FractionalDigits)
	if err != nil {
		return err
	}
	*view = after
	return h.writeCancelledOrderHistory(ctx, tx, command, before, after)
}

func (h paymentOrderHandler) writeCancelledOrderHistory(ctx context.Context, tx pgx.Tx,
	command cancelOrderCommand, before, after PaymentOrder,
) error {
	return WriteHistory(ctx, tx, h.writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: after.Reference, TargetKind: paymentOrderTargetKind,
			TargetRevision: after.Revision, PreviousRevision: before.Revision,
			Action: PaymentOrderCancelledAction,
			Actor:  command.actor.ID, Office: string(command.actor.Office),
			PreviousState: before.State, NextState: after.State,
			ChangedFields: []string{paymentOrderFieldState},
			Reason:        command.reason,
			Purpose:       paymentOrderPurpose, BasisReference: h.pack.Edition,
			Channel:              channelForPaymentActor(command.actor),
			CorrelationReference: command.requestID,
		},
		Before: before, After: after,
	})
}

func (h paymentOrderHandler) authorizeOrderOwner(ctx context.Context, actor auth.Principal,
	row storedPaymentOrder,
) error {
	registrations := orderOwnerRegistrations(row)
	if len(registrations) == 0 {
		return domain.ErrNotFound
	}
	if h.registry == nil {
		return domain.ErrUnavailable
	}
	for _, reference := range registrations {
		if err := h.authorizeOwnerRegistration(ctx, actor, reference); err != nil {
			return err
		}
	}
	return nil
}

func orderOwnerRegistrations(row storedPaymentOrder) []string {
	if row.Kind == PaymentOrderKindComposed && len(row.Lines) > 0 {
		return uniqueOrderRegistrations(row.Lines)
	}
	if row.RegistrationReference == "" {
		return nil
	}
	return []string{row.RegistrationReference}
}

func uniqueOrderRegistrations(lines []storedPaymentOrderLine) []string {
	refs := make([]string, 0, len(lines))
	seen := make(map[string]bool, len(lines))
	for _, line := range lines {
		if line.RegistrationReference == "" || seen[line.RegistrationReference] {
			continue
		}
		seen[line.RegistrationReference] = true
		refs = append(refs, line.RegistrationReference)
	}
	return refs
}

func (h paymentOrderHandler) authorizeOwnerRegistration(ctx context.Context, actor auth.Principal,
	reference string,
) error {
	registration, err := h.registry.Registration(ctx, reference)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return domain.ErrNotFound
		}
		return err
	}
	taxpayer := strings.TrimSpace(registration.TaxpayerReference)
	if taxpayer == "" {
		return domain.ErrNotFound
	}
	scope, err := h.registry.AccountScope(ctx, taxpayer, actor.ID)
	if err != nil {
		return err
	}
	if scope.Owner == "" {
		return domain.ErrNotFound
	}
	if scope.Owner != actor.ID {
		return domain.NewForbidden(domain.ReasonOwnerOnly, orderReferencePointer,
			"Only the taxpayer owner may cancel the payment order.")
	}
	return nil
}
