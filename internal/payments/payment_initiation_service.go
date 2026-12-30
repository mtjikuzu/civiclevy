package payments

import (
	"context"
	"crypto/rand"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

// PaymentOrderInitiationsPath prepares a payment from an existing order.
const PaymentOrderInitiationsPath = PaymentOrderPath + "/initiations"

const (
	endToEndField                      = "end_to_end_id"
	paymentOrderInitiatedHistoryAction = "payment_order_initiated"
)

var paymentOrderInitiationAccess = httproute.Access{
	Roles: paymentOrderReadAccess.Roles, Ownership: paymentOrderAccessScope,
	Office: accessNone, RequiresPrincipal: true,
	Description: "Callers who may read the order may prepare a bank transfer for its full amount.",
}

// WithPaymentInitiator supplies the adapter that prepares bank links.
func WithPaymentInitiator(port PaymentInitiator) PaymentOrderOption {
	return func(h *paymentOrderHandler) { h.initiator = port }
}

func (h paymentOrderHandler) handleInitiation(w http.ResponseWriter, r *http.Request) {
	actor, _ := auth.PrincipalFrom(r.Context())
	var result PaymentInitiation
	err := h.db.WithTx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return h.initiateOrder(ctx, tx, actor, r.PathValue("order"), &result)
	})
	if err != nil {
		writePaymentOrderError(w, r, err)
		return
	}
	writePayoutJSON(w, http.StatusOK, result)
}

func (h paymentOrderHandler) initiateOrder(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	reference string, result *PaymentInitiation,
) error {
	row, found, err := lockPaymentOrderByReference(ctx, tx, reference)
	if err != nil {
		return err
	}
	if !found {
		return domain.ErrNotFound
	}
	row.Lines, err = loadPaymentOrderLines(ctx, tx, row.Reference)
	if err != nil {
		return err
	}
	if !hasPaymentStaffRole(actor) {
		if err := h.authorizeScope(ctx, actor, row); err != nil {
			return err
		}
	}
	return h.prepareTransfer(ctx, tx, actor, row, result)
}

func (h paymentOrderHandler) prepareTransfer(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	row storedPaymentOrder, result *PaymentInitiation,
) error {
	now := h.clock.Now().UTC()
	transfer, err := bankTransferFor(h.pack, row, countrypack.StatutoryDay(h.pack, now))
	if err != nil {
		return err
	}
	if h.initiator == nil {
		return domain.ErrUnavailable
	}
	transfer.EndToEndID = initiationPrefix + rand.Text()
	*result, err = h.initiator.Initiate(ctx, transfer)
	if err != nil {
		return err
	}
	if result.EndToEndID != transfer.EndToEndID || result.Link == "" || result.QRPayload == "" {
		return domain.ErrUnavailable
	}
	before := row
	row.EndToEndID = transfer.EndToEndID
	row.Revision++
	row.UpdatedAt = now
	if err := saveInitiation(ctx, tx, row, transfer); err != nil {
		return err
	}
	return WriteHistory(ctx, tx, h.writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: row.Reference, TargetKind: paymentOrderTargetKind, Action: paymentOrderInitiatedHistoryAction,
			PreviousRevision: before.Revision, TargetRevision: row.Revision,
			PreviousState: row.State, NextState: row.State, ChangedFields: []string{endToEndField},
			Actor: actor.ID, Office: string(actor.Office), Channel: channelForPaymentActor(actor),
			CorrelationReference: api.RequestID(ctx), Purpose: paymentOrderPurpose, BasisReference: h.pack.Edition,
		},
		Before: before, After: row,
	})
}
