package payments

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

var refundOperatorCreateAccess = httproute.Access{
	Roles:             []string{RolePaymentsOfficer, RoleRefundOfficer},
	Ownership:         accessNone,
	Office:            accessNone,
	RequiresPrincipal: true,
	Description:       "Payments and refund officers register a refund operator with its licence, bond, disclosed commission and acting principal.",
}

var refundOperatorReadAccess = httproute.Access{
	Roles:             paymentStaffRoles,
	Ownership:         accessNone,
	Office:            accessNone,
	RequiresPrincipal: true,
	Description:       "Payments staff roles read a refund operator and its observed time from exit stamp to payout against the pack's exit window days.",
}

type refundOperatorHandler struct {
	svc *RefundOperatorService
}

// NewRefundOperatorHandler exposes refund operator registration and reads.
func NewRefundOperatorHandler(svc *RefundOperatorService) http.Handler {
	h := refundOperatorHandler{svc: svc}
	mux := httproute.NewMux()
	mux.Handle(RefundOperatorsPath, h.handleCreate, httproute.POST(refundOperatorCreateAccess))
	mux.Handle(RefundOperatorPath, h.handleGet, httproute.GET(refundOperatorReadAccess))
	mux.HandleUnattended("/", func(w http.ResponseWriter, r *http.Request) {
		api.WriteErrorProblem(w, r, domain.ErrNotFound)
	})
	return mux
}

func (h refundOperatorHandler) handleCreate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed})
		return
	}
	actor, ok := paymentPrincipal(w, r)
	if !ok {
		return
	}
	var req CreateRefundOperatorRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	operator, err := h.svc.Create(r.Context(), actor, api.RequestID(r.Context()), req)
	if err != nil {
		writePaymentError(w, r, err)
		return
	}
	writePaymentJSON(w, http.StatusCreated, operator)
}

func (h refundOperatorHandler) handleGet(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed})
		return
	}
	actor, ok := paymentPrincipal(w, r)
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	operator, err := h.svc.Get(r.Context(), actor, api.RequestID(r.Context()), r.PathValue("operator"))
	if err != nil {
		writePaymentError(w, r, err)
		return
	}
	writePaymentJSON(w, http.StatusOK, operator)
}
