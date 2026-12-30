package payments

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

const (
	planTerminationProposeAccessDescription  = "A Payments officer proposes terminating an active or in-grace plan. The plan must be active or in grace and a caller outside the Payments officer roles receives 403 role_missing; a plan in another state answers 409 plan_not_active."
	planTerminationDecisionAccessDescription = "An officer holding the next role pinned by the termination review approves or rejects a proposed termination. The proposer receives 403 maker_is_approver, a caller outside the next role receives 403 role_not_in_band, and a plan that is no longer terminating answers 409 plan_not_active."
)

var planTerminationProposeAccess = httproute.Access{
	Roles: []string{}, Ownership: accessNone, Office: accessNone,
	SeparationOfDuty: true, RequiresPrincipal: true,
	Description: planTerminationProposeAccessDescription,
}

var planTerminationDecisionAccess = httproute.Access{
	Roles: []string{}, Ownership: accessNone, Office: accessNone,
	SeparationOfDuty: true, RequiresPrincipal: true,
	Description: planTerminationDecisionAccessDescription,
}

func (h planHandler) handleProposeTermination(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r, http.MethodPost)
	if !ok {
		return
	}
	var req PlanTerminationRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	ctx := r.Context()
	termination, err := h.svc.ProposeTermination(ctx, actor, api.RequestID(ctx),
		r.PathValue("plan"), req)
	if err != nil {
		writePlanSimulationError(w, r, err)
		return
	}
	writePayoutJSON(w, http.StatusCreated, termination)
}

func (h planHandler) handleTerminationDecision(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r, http.MethodPost)
	if !ok {
		return
	}
	var req PlanTerminationDecisionRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	ctx := r.Context()
	termination, err := h.svc.DecideTermination(ctx, actor, api.RequestID(ctx),
		r.PathValue("termination"), req)
	if err != nil {
		writePlanSimulationError(w, r, err)
		return
	}
	writePayoutJSON(w, http.StatusOK, termination)
}
