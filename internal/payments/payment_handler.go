package payments

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

const (
	paymentCacheControlHeader = "Cache-Control"
	paymentCacheControlNone   = "no-store"
)

var paymentReadAccess = httproute.Access{
	Roles: paymentStaffRoles, Ownership: accessNone, Office: accessNone,
	RequiresPrincipal: true,
	Description:       "Payments staff roles read a recorded payment and its arrival identity.",
}

var paymentCancellationAccess = httproute.Access{
	Roles: []string{RolePaymentsOfficer}, Ownership: accessNone, Office: accessNone,
	RequiresPrincipal: true,
	Description:       "A payments officer cancels a received payment with a reason, refusing cleared or already cancelled payments.",
}

var paymentProblemReportAccess = httproute.Access{
	Roles: []string{RolePaymentsOfficer}, Ownership: accessNone, Office: accessNone,
	RequiresPrincipal: true,
	Description:       "An officer whose role grants manage_payments reports a cleared payment as a problem.",
}

type paymentHandler struct {
	svc *PaymentService
}

// NewPaymentHandler exposes the recorded payment read, cancellation and problem reports.
func NewPaymentHandler(svc *PaymentService) http.Handler {
	h := paymentHandler{svc: svc}
	mux := httproute.NewMux()
	mux.Handle(PaymentPath, h.handleGet, httproute.GET(paymentReadAccess))
	mux.Handle(ParityChecksPath, h.handleGet, httproute.GET(httproute.Access{
		Roles: paymentStaffRoles, Ownership: accessNone, Office: accessNone, RequiresPrincipal: true,
		Description: "Payments staff may inspect ledger parity by value day.",
	}))
	mux.Handle(PaymentCancellationPath, h.handleCancel, httproute.POST(paymentCancellationAccess))
	problemAccess := paymentProblemReportAccess
	if svc != nil && svc.pack != nil && len(svc.pack.Permissions[PermissionManagePayments]) > 0 {
		problemAccess.Roles = svc.pack.Permissions[PermissionManagePayments]
	}
	mux.Handle(PaymentProblemReportPath, h.handleProblemReport, httproute.POST(problemAccess))
	mux.HandleUnattended("/", func(w http.ResponseWriter, r *http.Request) {
		api.WriteErrorProblem(w, r, domain.ErrNotFound)
	})
	return mux
}

func (h paymentHandler) handleProblemReport(w http.ResponseWriter, r *http.Request) {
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
	var req PaymentProblemReportRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	view, err := h.svc.ReportProblem(r.Context(), actor, api.RequestID(r.Context()),
		r.PathValue("payment"), req)
	if err != nil {
		writePaymentError(w, r, err)
		return
	}
	writePaymentJSON(w, http.StatusOK, view)
}

func (h paymentHandler) handleCancel(w http.ResponseWriter, r *http.Request) {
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
	var req PaymentCancellationRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	view, err := h.svc.Cancel(r.Context(), actor, api.RequestID(r.Context()),
		r.PathValue("payment"), req)
	if err != nil {
		writePaymentError(w, r, err)
		return
	}
	writePaymentJSON(w, http.StatusOK, view)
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
	w.Header().Set(paymentCacheControlHeader, paymentCacheControlNone)
	var view any
	var err error
	ctx := r.Context()
	if day := r.PathValue("day"); day != "" {
		view, err = h.svc.ParityChecks(ctx, actor, api.RequestID(ctx), day)
	} else {
		view, err = h.svc.Get(ctx, actor, api.RequestID(ctx), r.PathValue("payment"))
	}
	if err != nil {
		writePaymentError(w, r, err)
		return
	}
	writePaymentJSON(w, http.StatusOK, view)
}
