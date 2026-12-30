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

type chequeHandler struct {
	svc *ChequeService
}

// NewChequeHandler exposes the cheque register reads.
func NewChequeHandler(svc *ChequeService) http.Handler {
	h := chequeHandler{svc: svc}
	mux := httproute.NewMux()
	mux.Handle(ChequesPath, h.handleList, httproute.GET(chequeReadAccess))
	mux.Handle(ChequePath, h.handleGet, httproute.GET(chequeReadAccess))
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
	w.Header().Set("Cache-Control", "no-store")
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
	w.Header().Set("Cache-Control", "no-store")
	view, err := h.svc.Get(r.Context(), actor, api.RequestID(r.Context()),
		r.PathValue(chequePathParam))
	if err != nil {
		writePaymentError(w, r, err)
		return
	}
	writePaymentJSON(w, http.StatusOK, view)
}
