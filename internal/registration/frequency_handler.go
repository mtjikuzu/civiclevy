package registration

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

func (h handler) frequencyRoutes(mux *httproute.Mux) {
	const path = "/api/v1/frequency-changes"
	owner := httproute.Access{Roles: []string{accessRoleApplicant, accessRoleMaker}, Ownership: accessOwnerOrMaker, Office: accessOfficeParty, RequiresPrincipal: true,
		Description: "The taxpayer owner or a maker in the serving office may propose a change."}
	queue := httproute.Access{Roles: []string{accessRoleSupervisor, string(auth.RoleCommissioner)}, Ownership: accessOwnershipStaffSameOffice, Office: accessOfficeParty, RequiresPrincipal: true,
		Description: "Supervisors see pending cases and commissioners see recommended cases in their office."}
	mux.Handle(path, h.frequencyCollection, httproute.POST(owner), httproute.GET(queue))
	owner.Description = "Only the original proposer may view the request."
	mux.Handle(path+"/{reference}", h.frequencyRead, httproute.GET(owner))
	owner.Roles = append(owner.Roles, queue.Roles...)
	owner.SeparationOfDuty = true
	owner.Description = "The proposer may revise or withdraw. Independent supervisors recommend or return. A separate commissioner decides in the serving office."
	mux.Handle(path+"/{reference}/actions", h.frequencyAct, httproute.POST(owner))
}

func (h handler) frequencyCollection(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		h.frequencyRead(w, r)
	case http.MethodPost:
		actor, req, ok := decodeAction[frequencyProposal](w, r)
		if ok {
			h.frequencyWrite(w, r, frequencyCommand{actor: actor, proposal: req})
		}
	default:
		writeMethodNotAllowed(w, r, allowGetPost)
	}
}

func (h handler) frequencyAct(w http.ResponseWriter, r *http.Request) {
	actor, req, ok := decodeAction[frequencyAction](w, r)
	if ok {
		h.frequencyWrite(w, r, frequencyCommand{actor: actor, reference: r.PathValue("reference"), frequencyAction: req})
	}
}

func (h handler) frequencyWrite(w http.ResponseWriter, r *http.Request, cmd frequencyCommand) {
	cmd.requestID = api.RequestID(r.Context())
	c, err := h.svc.changeFrequency(r.Context(), cmd)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, c)
}

func (h handler) frequencyRead(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	actor, ok := principalFrom(w, r)
	if !ok {
		return
	}
	ref := r.PathValue("reference")
	cases, err := h.svc.readFrequency(r.Context(), actor, api.RequestID(r.Context()), ref)
	if err != nil {
		writeError(w, r, err)
		return
	}
	if ref != "" {
		writeJSON(w, cases[0])
		return
	}
	writeJSON(w, cases)
}
