package registration

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
)

func (h handler) proposeDetails(w http.ResponseWriter, r *http.Request) {
	actor, req, ok := decodeAction[detailProposal](w, r)
	if ok {
		h.writeDetails(w, r, detailCommand{actor: actor, detailProposal: req})
	}
}

func (h handler) approveDetails(w http.ResponseWriter, r *http.Request) {
	actor, req, ok := decodeAction[struct {
		Version int `json:"version"`
	}](w, r)
	if ok {
		h.writeDetails(w, r, detailCommand{actor: actor, approve: true, detailProposal: detailProposal{Version: req.Version}})
	}
}

func (h handler) writeDetails(w http.ResponseWriter, r *http.Request, cmd detailCommand) {
	cmd.requestID, cmd.tin, cmd.reference = api.RequestID(r.Context()), r.PathValue("tin"), r.PathValue("reference")
	v, err := h.svc.changeDetails(r.Context(), cmd)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, v)
}
