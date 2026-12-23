package registration

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
)

func (h handler) handleTransferAcceptanceTasks(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	principal, ok := principalFrom(w, r)
	if !ok {
		return
	}
	tasks, err := h.svc.ListTransferAcceptanceTasks(r.Context(), principal, api.RequestID(r.Context()))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, tasks)
}

func (h handler) handleAcceptTransfer(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, r, http.MethodPost)
		return
	}
	principal, ok := principalFrom(w, r)
	if !ok {
		return
	}
	c, err := h.svc.AcceptTransfer(r.Context(), principal, api.RequestID(r.Context()), r.PathValue("reference"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, c)
}

func (h handler) handleTransferClosure(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, req, ok := decodeAction[ReasonRequest](w, r)
		if !ok {
			return
		}
		c, err := h.svc.closeTransfer(r.Context(), principal, api.RequestID(r.Context()), r.PathValue("reference"), action, req)
		if err != nil {
			writeError(w, r, err)
			return
		}
		writeJSON(w, c)
	}
}
