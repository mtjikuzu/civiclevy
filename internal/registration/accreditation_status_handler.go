package registration

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
)

func (h handler) handleAccreditationProposal(w http.ResponseWriter, r *http.Request) {
	actor, p, ok := decodeAction[accreditationProposal](w, r)
	if ok {
		h.runAccreditationChange(w, r, accreditationCommand{actor: actor, proposal: p})
	}
}
func (h handler) handleAccreditationApproval(w http.ResponseWriter, r *http.Request) {
	actor, p, ok := decodeAction[accreditationDecision](w, r)
	if ok {
		h.runAccreditationChange(w, r, accreditationCommand{actor: actor, proposal: accreditationProposal{Revision: p.Revision}, request: r.PathValue("request")})
	}
}
func (h handler) runAccreditationChange(w http.ResponseWriter, r *http.Request, c accreditationCommand) {
	c.requestID = api.RequestID(r.Context())
	c.reference = r.PathValue("reference")
	out, err := h.svc.changeAccreditation(r.Context(), c)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, out)
}
func (h handler) handleAccreditationStatus(w http.ResponseWriter, r *http.Request) {
	actor, ok := principalFrom(w, r)
	if !ok {
		return
	}
	out, err := h.svc.accreditationOn(r.Context(), actor, api.RequestID(r.Context()), r.PathValue("reference"), r.URL.Query().Get("date"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, out)
}

func (h handler) handleExpiringAccreditations(w http.ResponseWriter, r *http.Request) {
	actor, ok := principalFrom(w, r)
	if !ok {
		return
	}
	out, err := h.svc.expiringAccreditations(r.Context(), actor, api.RequestID(r.Context()), r.URL.Query()["days"])
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, out)
}
