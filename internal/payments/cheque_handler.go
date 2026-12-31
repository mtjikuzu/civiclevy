package payments

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

var chequeReadAccess = httproute.Access{
	Roles: paymentStaffRoles, Ownership: accessNone, Office: accessNone,
	RequiresPrincipal: true,
	Description:       "Payments staff roles read the cheque register and one cheque.",
}

var chequeDishonourAccess = httproute.Access{
	Roles: []string{RolePaymentsOfficer}, Ownership: accessNone, Office: accessNone,
	RequiresPrincipal: true,
	Description:       "An officer whose role grants manage_payments records a bank return against a cheque.",
}

type chequeHandler struct {
	svc *ChequeService
}

// NewChequeHandler exposes the cheque register reads.
func NewChequeHandler(svc *ChequeService) http.Handler {
	h := chequeHandler{svc: svc}
	mux := httproute.NewMux()
	mux.Handle(ChequesPath, h.handleList, httproute.GET(chequeReadAccess))
	mux.Handle(ChequePath, h.handleGet, httproute.GET(chequeReadAccess))
	dishonourAccess := chequeDishonourAccess
	if svc != nil && svc.pack != nil && len(svc.pack.Permissions[PermissionManagePayments]) > 0 {
		dishonourAccess.Roles = svc.pack.Permissions[PermissionManagePayments]
	}
	mux.Handle(ChequeDishonourPath, h.handleDishonour, httproute.POST(dishonourAccess))
	mux.HandleUnattended("/", func(w http.ResponseWriter, r *http.Request) {
		api.WriteErrorProblem(w, r, domain.ErrNotFound)
	})
	return mux
}

func (h chequeHandler) handleList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed})
		return
	}
	actor, ok := paymentPrincipal(w, r)
	if !ok {
		return
	}
	w.Header().Set(paymentCacheControlHeader, paymentCacheControlNone)
	cheques, err := h.svc.List(r.Context(), actor, api.RequestID(r.Context()))
	if err != nil {
		writePaymentError(w, r, err)
		return
	}
	writePaymentJSON(w, http.StatusOK, cheques)
}

func (h chequeHandler) handleGet(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed})
		return
	}
	actor, ok := paymentPrincipal(w, r)
	if !ok {
		return
	}
	w.Header().Set(paymentCacheControlHeader, paymentCacheControlNone)
	view, err := h.svc.Get(r.Context(), actor, api.RequestID(r.Context()),
		r.PathValue(chequePathParam))
	if err != nil {
		writePaymentError(w, r, err)
		return
	}
	writePaymentJSON(w, http.StatusOK, view)
}

func (h chequeHandler) handleDishonour(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed})
		return
	}
	actor, ok := paymentPrincipal(w, r)
	if !ok {
		return
	}
	w.Header().Set(paymentCacheControlHeader, paymentCacheControlNone)
	var req ChequeDishonourRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	view, err := h.svc.Dishonour(r.Context(), actor, api.RequestID(r.Context()),
		r.PathValue(chequePathParam), req)
	if err != nil {
		writePaymentError(w, r, err)
		return
	}
	writePaymentJSON(w, http.StatusOK, view)
}
