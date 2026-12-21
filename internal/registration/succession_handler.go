package registration

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
)

func (h handler) handleSuccession(w http.ResponseWriter, r *http.Request) {
	actor, req, ok := decodeAction[successionRequest](w, r)
	if !ok {
		return
	}
	h.runSuccession(w, r, successionCommand{actor: actor, request: req})
}

func (h handler) handleSuccessionApproval(w http.ResponseWriter, r *http.Request) {
	actor, req, ok := decodeAction[successionApproval](w, r)
	if !ok {
		return
	}
	h.runSuccession(w, r, successionCommand{actor: actor, approval: req, reference: r.PathValue("reference")})
}

func (h handler) runSuccession(w http.ResponseWriter, r *http.Request, c successionCommand) {
	c.requestID = api.RequestID(r.Context())
	c.tin = r.PathValue("tin")
	out, err := h.svc.processSuccession(r.Context(), c)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, out)
}
