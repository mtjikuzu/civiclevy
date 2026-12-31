package payments

import (
	"context"
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

const (
	depositSlipPrepareAccessDescription  = "A till supervisor groups one day's reconciled takings for an office and mode into a numbered deposit slip; a caller without the till_supervisor role receives 403 role_missing and an office outside the caller's scope receives 403 office_scope."
	depositSlipDecisionAccessDescription = "A till supervisor other than the preparer approves or rejects a prepared deposit slip; the preparer receives 403 preparer_is_approver and a caller without the till_supervisor role receives 403 role_missing."
	depositSlipReceiptAccessDescription  = "A till supervisor records the bank's deposit receipt against an approved deposit slip; a caller without the till_supervisor role receives 403 role_missing."
	depositSlipDayCloseAccessDescription = "A till supervisor closes an office day once every session is reconciled and every slip carries a bank receipt; an unreconciled session answers 409 till_not_reconciled and a slip without a receipt answers 409 deposit_receipt_missing."
)

var depositSlipPrepareAccess = httproute.Access{
	Roles: []string{RoleTillSupervisor}, Ownership: accessNone, Office: accessNone,
	RequiresPrincipal: true, Description: depositSlipPrepareAccessDescription,
}

var depositSlipDecisionAccess = httproute.Access{
	Roles: []string{RoleTillSupervisor}, Ownership: accessNone, Office: accessNone,
	SeparationOfDuty: true, RequiresPrincipal: true,
	Description: depositSlipDecisionAccessDescription,
}

var depositSlipReceiptAccess = httproute.Access{
	Roles: []string{RoleTillSupervisor}, Ownership: accessNone, Office: accessNone,
	RequiresPrincipal: true, Description: depositSlipReceiptAccessDescription,
}

var depositSlipDayCloseAccess = httproute.Access{
	Roles: []string{RoleTillSupervisor}, Ownership: accessNone, Office: accessNone,
	RequiresPrincipal: true, Description: depositSlipDayCloseAccessDescription,
}

type depositSlipHandler struct {
	svc *DepositSlipService
}

// NewDepositSlipHandler exposes deposit slip preparation, decision, bank
// receipt capture and office day close. Every request answers 404 when the
// pack leaves the cash office disabled.
func NewDepositSlipHandler(svc *DepositSlipService) http.Handler {
	h := depositSlipHandler{svc: svc}
	mux := httproute.NewMux()
	mux.Handle(DepositSlipsPath, h.createSlip, httproute.POST(depositSlipPrepareAccess))
	mux.Handle(DepositSlipDecisionPath, h.decide, httproute.POST(depositSlipDecisionAccess))
	mux.Handle(DepositSlipBankReceiptPath, h.recordReceipt, httproute.POST(depositSlipReceiptAccess))
	mux.Handle(CashOfficeDayClosePath, h.closeDay, httproute.POST(depositSlipDayCloseAccess))
	mux.HandleUnattended("/", func(w http.ResponseWriter, r *http.Request) {
		api.WriteErrorProblem(w, r, domain.ErrNotFound)
	})
	return mux
}

func (h depositSlipHandler) enabled(w http.ResponseWriter, r *http.Request) bool {
	if h.svc != nil && h.svc.pack != nil && h.svc.pack.CashOfficeEnabled() {
		return true
	}
	api.WriteErrorProblem(w, r, domain.ErrNotFound)
	return false
}

func (h depositSlipHandler) createSlip(w http.ResponseWriter, r *http.Request) {
	if !h.enabled(w, r) {
		return
	}
	serveTillBody(w, r, http.StatusCreated,
		func(ctx context.Context, actor auth.Principal,
			request CreateDepositSlipRequest,
		) (DepositSlip, error) {
			return h.svc.CreateSlip(ctx, actor, api.RequestID(ctx), request)
		})
}

func (h depositSlipHandler) decide(w http.ResponseWriter, r *http.Request) {
	if !h.enabled(w, r) {
		return
	}
	serveTillBody(w, r, http.StatusOK,
		func(ctx context.Context, actor auth.Principal,
			request DepositSlipDecisionRequest,
		) (DepositSlip, error) {
			return h.svc.Decide(ctx, actor, api.RequestID(ctx),
				r.PathValue(depositSlipPathSlipParam), request)
		})
}

func (h depositSlipHandler) recordReceipt(w http.ResponseWriter, r *http.Request) {
	if !h.enabled(w, r) {
		return
	}
	serveTillBody(w, r, http.StatusOK,
		func(ctx context.Context, actor auth.Principal,
			request DepositSlipBankReceiptRequest,
		) (DepositSlip, error) {
			return h.svc.RecordBankReceipt(ctx, actor, api.RequestID(ctx),
				r.PathValue(depositSlipPathSlipParam), request)
		})
}

func (h depositSlipHandler) closeDay(w http.ResponseWriter, r *http.Request) {
	if !h.enabled(w, r) {
		return
	}
	if !tillAllowMethod(w, r, http.MethodPost) {
		return
	}
	actor, ok := payoutAccountPrincipal(w, r)
	if !ok {
		return
	}
	if r.ContentLength > 0 {
		var request CloseCashOfficeDayRequest
		if err := api.DecodeJSON(r, &request); err != nil {
			api.WriteErrorProblem(w, r, err)
			return
		}
	}
	day, err := h.svc.CloseOfficeDay(r.Context(), actor, api.RequestID(r.Context()),
		r.PathValue(fieldOffice), r.PathValue(depositSlipDayField))
	if err != nil {
		writePayoutError(w, r, err)
		return
	}
	writePayoutJSON(w, http.StatusOK, day)
}
