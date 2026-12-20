package registration

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
)

func (h handler) handleRepresentativeRegistration(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeAction[RepresentativeRegistrationRequest](w, r)
	if !ok {
		return
	}
	agent, err := h.svc.RegisterRepresentative(r.Context(), principal, api.RequestID(r.Context()),
		r.PathValue("tin"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, agent)
}
