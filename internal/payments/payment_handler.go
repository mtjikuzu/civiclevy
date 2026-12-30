package payments

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

var paymentReadAccess = httproute.Access{
	Roles: paymentStaffRoles, Ownership: accessNone, Office: accessNone,
	RequiresPrincipal: true,
	Description:       "Payments staff roles read a recorded payment and its arrival identity.",
}

type paymentHandler struct {
	svc *PaymentService
}

// NewPaymentHandler exposes the recorded payment read.
func NewPaymentHandler(svc *PaymentService) http.Handler {
	h := paymentHandler{svc: svc}
	mux := httproute.NewMux()
	mux.Handle(PaymentPath, h.handleGet, httproute.GET(paymentReadAccess))
	mux.HandleUnattended("/", func(w http.ResponseWriter, r *http.Request) {
		api.WriteErrorProblem(w, r, domain.ErrNotFound)
	})
	return mux
}

func (h paymentHandler) handleGet(w http.ResponseWriter, r *http.Request) {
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
		r.PathValue("payment"))
	if err != nil {
		writePaymentError(w, r, err)
		return
	}
	writePaymentJSON(w, http.StatusOK, view)
}
