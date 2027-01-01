package payments

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
)

var agencyClaimCreateAccess = httproute.Access{
	Roles: []string{RoleRefundOfficer}, Ownership: accessNone, Office: accessNone,
	RequiresPrincipal: true,
	Description:       "A refund officer records an agency claim when the pack enables payments.refunds.agencyOffsets. An unknown agency answers 422 agency_unknown at /agency, a blank basis answers 422 basis_required at /basis and a missing or malformed digest answers 422 evidence_required at /evidence_sha256.",
}

var agencyClaimReadAccess = httproute.Access{
	Roles:     []string{RolePaymentsOfficer, RoleRefundOfficer, RoleRefundApprover},
	Ownership: accessNone, Office: accessNone, RequiresPrincipal: true,
	Description: "Payments officers, refund officers and refund approvers read one agency claim. Other authenticated callers, including the taxpayer, receive 404.",
}

var agencyClaimDecisionAccess = httproute.Access{
	Roles: []string{RoleRefundOfficer, RoleRefundApprover}, Ownership: accessNone,
	Office: accessNone, RequiresPrincipal: true, SeparationOfDuty: true,
	Description: "A second refund officer approves, rejects or withdraws an agency claim. The maker receives 403 maker_is_approver.",
}

type agencyClaimHandler struct {
	svc *AgencyClaimService
}

// NewAgencyClaimHandler exposes agency claim writes and reads when the pack
// enables payments.refunds.agencyOffsets.
func NewAgencyClaimHandler(svc *AgencyClaimService) http.Handler {
	h := agencyClaimHandler{svc: svc}
	mux := httproute.NewMux()
	mux.Handle(AgencyClaimsPath, h.handleCreate, httproute.POST(agencyClaimCreateAccess))
	mux.Handle(AgencyClaimPath, h.handleGet, httproute.GET(agencyClaimReadAccess))
	mux.Handle(AgencyClaimDecisionPath, h.handleDecision, httproute.POST(agencyClaimDecisionAccess))
	mux.HandleUnattended("/", func(w http.ResponseWriter, r *http.Request) {
		api.WriteErrorProblem(w, r, domain.ErrNotFound)
	})
	return mux
}

func (h agencyClaimHandler) handleCreate(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r, http.MethodPost)
	if !ok {
		return
	}
	if !canRecordAgencyClaim(actor) {
		writeAgencyClaimForbidden(w, r)
		return
	}
	h.replayable(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req CreateAgencyClaimRequest
		if err := api.DecodeJSON(r, &req); err != nil {
			api.WriteErrorProblem(w, r, err)
			return
		}
		claim, err := h.svc.Create(r.Context(), actor, api.RequestID(r.Context()), req)
		if err != nil {
			writePayoutError(w, r, err)
			return
		}
		writePayoutJSON(w, http.StatusCreated, claim)
	})).ServeHTTP(w, r)
}

// replayable stores the response under the caller's Idempotency-Key so a
// repeated request records one claim, not two. Without a store there is
// nothing to replay from and the request runs once.
func (h agencyClaimHandler) replayable(next http.Handler) http.Handler {
	if h.svc.store == nil {
		return next
	}
	return idempotency.New(h.svc.store).Handler(next)
}

func (h agencyClaimHandler) handleGet(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r, http.MethodGet)
	if !ok {
		return
	}
	if !canReadAgencyClaim(actor) {
		// Staff-only data: hide that the claim exists.
		api.WriteErrorProblem(w, r, domain.ErrNotFound)
		return
	}
	claim, err := h.svc.Get(r.Context(), actor, api.RequestID(r.Context()),
		r.PathValue("agency_claim"))
	if err != nil {
		writePayoutError(w, r, err)
		return
	}
	writePayoutJSON(w, http.StatusOK, claim)
}

func (h agencyClaimHandler) handleDecision(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r, http.MethodPost)
	if !ok {
		return
	}
	if !canDecideAgencyClaim(actor) {
		writeAgencyClaimForbidden(w, r)
		return
	}
	var req AgencyClaimDecisionRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	claim, err := h.svc.Decide(r.Context(), actor, api.RequestID(r.Context()),
		r.PathValue("agency_claim"), req)
	if err != nil {
		writePayoutError(w, r, err)
		return
	}
	writePayoutJSON(w, http.StatusOK, claim)
}

func (h agencyClaimHandler) prepare(w http.ResponseWriter, r *http.Request,
	method string,
) (auth.Principal, bool) {
	if !h.svc.enabled() {
		api.WriteErrorProblem(w, r, domain.ErrNotFound)
		return auth.Principal{}, false
	}
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != method {
		w.Header().Set("Allow", method)
		api.WriteProblem(w, r, api.Problem{
			Status: http.StatusMethodNotAllowed, Title: http.StatusText(http.StatusMethodNotAllowed),
			Instance: api.RequestID(r.Context()),
		})
		return auth.Principal{}, false
	}
	principal, ok := auth.PrincipalFrom(r.Context())
	if !ok {
		api.WriteErrorProblem(w, r, domain.ErrUnauthorized)
		return auth.Principal{}, false
	}
	return principal, true
}

func writeAgencyClaimForbidden(w http.ResponseWriter, r *http.Request) {
	api.WriteErrorProblem(w, r, domain.NewForbidden(domain.ReasonRoleMissing, agencyClaimRolesPointer,
		agencyClaimRoleDetail))
}
