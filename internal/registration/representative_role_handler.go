package registration

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
)

func (h handler) handleRoleChangePropose(w http.ResponseWriter, r *http.Request) {
	actor, req, ok := decodeAction[RepresentativeRoleChangeRequest](w, r)
	if !ok {
		return
	}
	change, err := h.svc.ProposeRepresentativeRoleChange(r.Context(), actor, api.RequestID(r.Context()),
		r.PathValue("tin"), r.PathValue("agent"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, change)
}

func (h handler) handleRoleChangeApprove(w http.ResponseWriter, r *http.Request) {
	actor, req, ok := decodeOptionalAction[RepresentativeRoleDecisionRequest](w, r)
	if !ok {
		return
	}
	change, err := h.svc.ApproveRepresentativeRoleChange(r.Context(), actor, api.RequestID(r.Context()),
		r.PathValue("tin"), r.PathValue("agent"), r.PathValue("request"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, change)
}

func (h handler) handleRoleChangeReject(w http.ResponseWriter, r *http.Request) {
	actor, req, ok := decodeAction[RepresentativeRoleDecisionRequest](w, r)
	if !ok {
		return
	}
	change, err := h.svc.RejectRepresentativeRoleChange(r.Context(), actor, api.RequestID(r.Context()),
		r.PathValue("tin"), r.PathValue("agent"), r.PathValue("request"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, change)
}
