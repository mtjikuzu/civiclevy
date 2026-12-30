package payments

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

// Non-tax order payment route, history action and evidence identifiers.
const (
	PaymentOrderPaymentPath = "/api/v1/payment-orders/{order}/payment"

	paymentOrderPaidHistoryAction = "payment_order_paid"
	paymentClearedEventPrefix     = "payment-cleared:"
	paymentValueDatePointer       = "/value_date"
)

var paymentOrderPayAccess = httproute.Access{
	Roles:             paymentStaffRoles,
	Ownership:         accessNone,
	Office:            accessNone,
	RequiresPrincipal: true,
	Description:       "Payments staff may pay an issued non-tax order and send its cleared evidence. A caller without a staff role receives 403 role_missing, an order that is not non-tax receives 409 not_allowed, a closed order receives 409 order_closed, an expired order receives 409 payment_reference_expired, an unknown revenue code answers 422 revenue_code_unknown at /revenue_code, and a missing channel or bank account or an invalid value date answers 422.",
}

// PayPaymentOrderRequest records the payment of one issued non-tax order.
type PayPaymentOrderRequest struct {
	Channel     string `json:"channel"`
	BankAccount string `json:"bank_account"`
	ValueDate   string `json:"value_date"`
}

func normalizePayPaymentOrderRequest(req PayPaymentOrderRequest) PayPaymentOrderRequest {
	req.Channel = strings.TrimSpace(req.Channel)
	req.BankAccount = strings.TrimSpace(req.BankAccount)
	req.ValueDate = strings.TrimSpace(req.ValueDate)
	return req
}

func validatePayPaymentOrderRequest(req PayPaymentOrderRequest) []api.FieldError {
	var issues []api.FieldError
	if req.Channel == "" {
		issues = append(issues, api.FieldError{
			Pointer: paymentChannelPointer, Reason: reasonOrderFieldRequired,
			Detail: "Supply the payment channel.",
		})
	}
	if req.BankAccount == "" {
		issues = append(issues, api.FieldError{
			Pointer: paymentBankAccountPointer, Reason: reasonOrderFieldRequired,
			Detail: "Supply the settlement bank account.",
		})
	}
	if !validOrderDay(req.ValueDate) {
		issues = append(issues, api.FieldError{
			Pointer: paymentValueDatePointer, Reason: reasonOrderInvalidDate,
			Detail: orderDateDetail,
		})
	}
	return issues
}

func nonTaxOrderPayable(order storedPaymentOrder, today string) error {
	if order.Kind != PaymentOrderKindNonTax {
		return domain.NewConflict(domain.ReasonNotAllowed, orderKindPointer,
			"Only a non-tax order can be paid here.")
	}
	if !paymentOrderCanMove(order.State, PaymentOrderStatePaid) {
		return domain.NewConflict(domain.ReasonOrderClosed, orderStatePointer,
			"The payment order is closed.")
	}
	if order.ValidUntil != "" && today >= order.ValidUntil {
		return domain.NewConflict(domain.ReasonPaymentReferenceExpired, orderReferencePointer,
			"The payment reference has expired.")
	}
	return nil
}

func nonTaxRevenueCodeIssue(pack *countrypack.Pack, code string) error {
	if _, ok := pack.RevenueAccount(code); ok {
		return nil
	}
	return newPaymentOrderValidationError(api.FieldError{
		Pointer: orderRevenueCodePointer, Reason: reasonRevenueCodeUnknown,
		Detail: reasonRevenueCodeUnknownMsg,
	})
}

func nonTaxPaymentEvidence(pack *countrypack.Pack, order storedPaymentOrder,
	req PayPaymentOrderRequest,
) (paymentcontract.PaymentCleared, error) {
	money, err := domain.NewMoney(order.Currency, pack.FractionalDigits, order.AmountMinor)
	if err != nil {
		return paymentcontract.PaymentCleared{}, fmt.Errorf("render non-tax order amount: %w", err)
	}
	var target *paymentcontract.Target
	if pack.PaymentChannelInEffect(req.Channel, req.ValueDate) {
		target = &paymentcontract.Target{
			Purpose: paymentcontract.PurposeNonTax, RevenueCode: order.RevenueCode,
		}
	}
	message := paymentcontract.Message{
		Message: ActionPaymentCleared,
		Evidence: paymentcontract.Evidence{
			PaymentReference: order.Reference, Amount: money.String(),
			Currency: order.Currency, ValueDate: req.ValueDate,
			Channel: req.Channel, BankAccount: req.BankAccount,
			PayerText: order.PayerText,
			Target:    target,
		},
	}
	payload, issues := paymentcontract.BuildPaymentCleared(message, pack.FractionalDigits)
	if len(issues) > 0 {
		return paymentcontract.PaymentCleared{}, newPaymentOrderValidationError(issues...)
	}
	return payload, nil
}

func publishPaymentOrderPaid(ctx context.Context, tx pgx.Tx,
	payload paymentcontract.PaymentCleared, reference string, at time.Time,
) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode cleared evidence for order %s: %w", reference, err)
	}
	return appendPaymentEvent(ctx, tx, Event{
		ID: paymentClearedEventPrefix + reference, Type: PaymentClearedType,
		Subject: payload.Subject(), Time: at.UTC(), Data: data,
	}, 0)
}

func (h paymentOrderHandler) handlePay(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	var req PayPaymentOrderRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		writePaymentOrderError(w, r, err)
		return
	}
	order, err := h.payOrder(r.Context(), principal, api.RequestID(r.Context()),
		r.PathValue("order"), req)
	if err != nil {
		writePaymentOrderError(w, r, err)
		return
	}
	writePayoutJSON(w, http.StatusOK, order)
}

type orderPaymentCommand struct {
	actor     auth.Principal
	requestID string
	reference string
	request   PayPaymentOrderRequest
	at        time.Time
	today     string
}

func (h paymentOrderHandler) payOrder(ctx context.Context, actor auth.Principal,
	requestID, reference string, req PayPaymentOrderRequest,
) (PaymentOrder, error) {
	if err := h.available(); err != nil {
		return PaymentOrder{}, err
	}
	req = normalizePayPaymentOrderRequest(req)
	if issues := validatePayPaymentOrderRequest(req); len(issues) > 0 {
		return PaymentOrder{}, newPaymentOrderValidationError(issues...)
	}
	reference = strings.TrimSpace(reference)
	if reference == "" {
		return PaymentOrder{}, domain.ErrNotFound
	}
	now := h.clock.Now().UTC()
	command := orderPaymentCommand{
		actor: actor, requestID: requestID, reference: reference, request: req,
		at: now, today: countrypack.StatutoryDay(h.pack, now),
	}
	var view PaymentOrder
	err := h.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return h.payOrderTx(ctx, tx, command, &view)
	})
	if err != nil {
		return PaymentOrder{}, err
	}
	return view, nil
}

func (h paymentOrderHandler) payOrderTx(ctx context.Context, tx pgx.Tx,
	command orderPaymentCommand, view *PaymentOrder,
) error {
	row, found, err := lockPaymentOrderByReference(ctx, tx, command.reference)
	if err != nil {
		return err
	}
	if !found {
		return domain.ErrNotFound
	}
	if err := nonTaxOrderPayable(row, command.today); err != nil {
		return err
	}
	if err := nonTaxRevenueCodeIssue(h.pack, row.RevenueCode); err != nil {
		return err
	}
	payload, err := nonTaxPaymentEvidence(h.pack, row, command.request)
	if err != nil {
		return err
	}
	if err := publishPaymentOrderPaid(ctx, tx, payload, row.Reference, command.at); err != nil {
		return err
	}
	row.State = PaymentOrderStatePaid
	row.Revision++
	row.UpdatedAt = command.at
	if err := updatePaymentOrderState(ctx, tx, row); err != nil {
		return err
	}
	*view, err = row.view(h.pack.FractionalDigits)
	if err != nil {
		return err
	}
	return h.writePaidOrderHistory(ctx, tx, command.actor, command.requestID, row, *view)
}

func (h paymentOrderHandler) writePaidOrderHistory(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, requestID string, row storedPaymentOrder, view PaymentOrder,
) error {
	return WriteHistory(ctx, tx, h.writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: row.Reference, TargetKind: paymentOrderTargetKind,
			TargetRevision: row.Revision, Action: paymentOrderPaidHistoryAction,
			Actor: actor.ID, Office: string(actor.Office),
			NextState: row.State, ChangedFields: []string{paymentOrderFieldState},
			Purpose: paymentOrderPurpose, BasisReference: h.pack.Edition,
			Channel: channelForPaymentActor(actor), CorrelationReference: requestID,
		},
		After: view,
	})
}
