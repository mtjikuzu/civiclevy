package registration

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
)

func (h handler) handleCustomsCodeLink(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeAction[CustomsCodeLinkRequest](w, r)
	if !ok {
		return
	}
	link, err := h.svc.LinkCustomsCode(r.Context(), principal, api.RequestID(r.Context()),
		r.PathValue("tin"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, link)
}
