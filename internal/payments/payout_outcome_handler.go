package payments

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

const payoutOutcomeAccessDescription = "A treasury officer with release_payout records a failed, recalled or unclaimed payout outcome."

type payoutOutcomeHandler struct {
	svc    *PayoutOutcomeService
	access httproute.Access
}

// NewPayoutOutcomeHandler exposes recording of payout instruction outcomes.
func NewPayoutOutcomeHandler(svc *PayoutOutcomeService) http.Handler {
	access := httproute.Access{
		Roles: payoutOutcomeRoles(svc), Ownership: accessNone, Office: accessNone,
		RequiresPrincipal: true, Description: payoutOutcomeAccessDescription,
	}
	h := payoutOutcomeHandler{svc: svc, access: access}
	mux := httproute.NewMux()
	mux.Handle(PayoutInstructionOutcomePath, h.record, httproute.POST(access))
	mux.HandleUnattended("/", func(w http.ResponseWriter, r *http.Request) {
		api.WriteErrorProblem(w, r, domain.ErrNotFound)
	})
	return mux
}

func payoutOutcomeRoles(svc *PayoutOutcomeService) []string {
	if svc == nil || svc.PayoutStatusService == nil {
		return nil
	}
	return svc.releasePayoutRoles()
}

func (h payoutOutcomeHandler) record(w http.ResponseWriter, r *http.Request) {
	w.Header().Set(refundCacheControl, refundCacheControlNoStore)
	actor, _ := auth.PrincipalFrom(r.Context())
	switch {
	case r.Method != http.MethodPost:
		w.Header().Set("Allow", http.MethodPost)
		api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed})
		return
	case actor.ID == "":
		api.WriteErrorProblem(w, r, domain.ErrUnauthorized)
		return
	case h.svc == nil || h.svc.PayoutStatusService == nil || h.svc.available() != nil:
		api.WriteErrorProblem(w, r, domain.ErrUnavailable)
		return
	case !h.svc.permitted(actor):
		api.WriteErrorProblem(w, r, domain.NewForbidden(domain.ReasonRoleMissing,
			payoutBatchRolesPointer, h.access.Description))
		return
	}
	var req PayoutOutcomeRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	out, err := h.svc.RecordOutcome(r.Context(), actor, api.RequestID(r.Context()),
		r.PathValue("instruction"), req)
	if err != nil {
		writePaymentError(w, r, err)
		return
	}
	writePaymentJSON(w, http.StatusOK, out)
}
