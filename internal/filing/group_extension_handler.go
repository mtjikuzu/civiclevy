package filing

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

// Group extension paths served by filing.NewRequestHandler.
const (
	GroupExtensionRequestsPath = "/api/v1/group-extension-requests"
	FilingRequestMembersPath   = "/api/v1/filing-requests/{request}/members"
)

var groupExtensionAccess = httproute.Access{
	Roles: []string{
		string(auth.RoleMaker), string(auth.RoleChecker), string(auth.RoleAuditor),
		string(auth.RoleSupervisor), string(auth.RoleCommissioner), string(auth.RoleService),
	},
	Ownership:         accessNoneValue,
	Office:            accessStaffScopeValue,
	SeparationOfDuty:  false,
	RequiresPrincipal: true,
	Description:       "An officer with a maker, checker, auditor, supervisor, commissioner or service role and an active office in scope. A caller without one of those roles receives 403 role_missing; an unassigned or out-of-scope office receives 403 office_scope.",
}

func (h requestHandler) handleCreateGroupExtension(w http.ResponseWriter, r *http.Request) {
	if !requireRequestMethod(w, r, http.MethodPost) {
		return
	}
	actor, ok := requestPrincipal(w, r)
	if !ok {
		return
	}
	var in GroupExtensionRequestInput
	if err := api.DecodeJSON(r, &in); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	view, err := h.svc.CreateGroupExtensionRequest(r.Context(), actor, in)
	if err != nil {
		writeRequestError(w, r, err)
		return
	}
	w.Header().Set("Location", "/api/v1/filing-requests/"+view.Reference)
	writeJSON(w, http.StatusCreated, view)
}

func (h requestHandler) handleGroupExtensionMembers(w http.ResponseWriter, r *http.Request) {
	if !requireRequestMethod(w, r, http.MethodGet) {
		return
	}
	actor, ok := requestPrincipal(w, r)
	if !ok {
		return
	}
	members, err := h.svc.ListGroupExtensionMembers(r.Context(), actor, r.PathValue("request"))
	if err != nil {
		writeRequestError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, members)
}
