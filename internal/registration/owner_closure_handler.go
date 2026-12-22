package registration

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
)

func (h handler) handleOwnerClosures(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		actor, ok := principalFrom(w, r)
		if !ok {
			return
		}
		views, err := h.svc.listOwnerClosures(r.Context(), actor, api.RequestID(r.Context()), r.PathValue("tin"))
		if err != nil {
			writeError(w, r, err)
			return
		}
		writeJSON(w, views)
		return
	}
	actor, req, ok := decodeAction[OwnerClosureProposal](w, r)
	if !ok {
		return
	}
	view, err := h.svc.proposeOwnerClosure(r.Context(), actor, api.RequestID(r.Context()), r.PathValue("tin"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, view)
}

func (h handler) handleOwnerClosureWithdrawal(w http.ResponseWriter, r *http.Request) {
	actor, req, ok := decodeAction[TypeStatusDecisionRequest](w, r)
	if !ok {
		return
	}
	view, err := h.svc.withdrawOwnerClosure(r.Context(), actor, api.RequestID(r.Context()), r.PathValue("tin"), r.PathValue("request"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, view)
}
