package registration

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
)

func (h handler) handleTraderEnquiry(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	principal, ok := principalFrom(w, r)
	if !ok {
		return
	}
	recipient := r.PathValue("recipient")
	if recipient == "" {
		recipient = r.URL.Query().Get("recipient")
	}
	tin := r.PathValue("tin")
	if tin == "" {
		tin = r.URL.Query().Get("tin")
	}
	enquiry, err := h.svc.TraderEnquiry(r.Context(), principal, api.RequestID(r.Context()), recipient, tin)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, enquiry)
}

func (h handler) handleCustomsParty(w http.ResponseWriter, r *http.Request) {
	preventResponseStorage(w)
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	principal, ok := principalFrom(w, r)
	if !ok {
		return
	}
	snapshot, err := h.svc.CustomsPartyByTIN(r.Context(), principal, api.RequestID(r.Context()), r.PathValue("tin"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, snapshot)
}

func (h handler) handleCustomsChange(w http.ResponseWriter, r *http.Request) {
	preventResponseStorage(w)
	actor, change, ok := decodeAction[customsChange](w, r)
	if !ok {
		return
	}
	out, err := h.svc.reconcileCustoms(r.Context(), customsInput{actor: actor, requestID: api.RequestID(r.Context()), tin: r.PathValue("tin"), change: change})
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, out)
}
