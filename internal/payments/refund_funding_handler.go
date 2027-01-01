package payments

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

type refundFundingHandler struct {
	svc    *RefundFundingService
	access httproute.Access
}

// NewRefundFundingHandler exposes the refund funding gate.
func NewRefundFundingHandler(svc *RefundFundingService) http.Handler {
	access := refundFundingAccess(svc)
	h := refundFundingHandler{svc: svc, access: access}
	mux := httproute.NewMux()
	record := access
	record.SeparationOfDuty = true
	record.Description = "A treasury officer with release_payout can record funding only if they neither made nor approved any included claim."
	mux.Handle(RefundFundingsPath, h.serve, httproute.POST(record), httproute.GET(access))
	mux.HandleUnattended("/", func(w http.ResponseWriter, r *http.Request) {
		api.WriteErrorProblem(w, r, domain.ErrNotFound)
	})
	return mux
}

func refundFundingAccess(svc *RefundFundingService) httproute.Access {
	return httproute.Access{
		Roles:             svc.releasePayoutRoles(),
		Ownership:         accessNone,
		Office:            accessNone,
		RequiresPrincipal: true,
		Description:       refundFundingAccessDescription,
	}
}

func (h refundFundingHandler) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set(refundCacheControl, refundCacheControlNoStore)
	if r.Method != http.MethodPost && r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET, POST")
		api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed})
		return
	}
	actor, _ := auth.PrincipalFrom(r.Context())
	if actor.ID == "" {
		api.WriteErrorProblem(w, r, domain.ErrUnauthorized)
		return
	}
	if err := h.svc.available(); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	if !h.svc.permitted(actor) {
		err := domain.NewForbidden(domain.ReasonRoleMissing, refundFundingRolesPointer, h.access.Description)
		api.WriteErrorProblem(w, r, err)
		return
	}
	if r.Method == http.MethodGet {
		h.list(w, r, actor)
		return
	}
	h.record(w, r, actor)
}

func (h refundFundingHandler) record(w http.ResponseWriter, r *http.Request, actor auth.Principal) {
	var req RefundFundingRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	funding, err := h.svc.Record(r.Context(), actor, api.RequestID(r.Context()), req)
	if err != nil {
		writePaymentError(w, r, err)
		return
	}
	writePaymentJSON(w, http.StatusCreated, funding)
}

func (h refundFundingHandler) list(w http.ResponseWriter, r *http.Request, actor auth.Principal) {
	fundings, err := h.svc.List(r.Context(), actor)
	if err != nil {
		writePaymentError(w, r, err)
		return
	}
	writePaymentJSON(w, http.StatusOK, fundings)
}
