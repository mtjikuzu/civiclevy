package registration

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
)

func (h handler) handleMandateOffer(w http.ResponseWriter, r *http.Request) {
	actor, req, ok := decodeAction[OfferMandateRequest](w, r)
	if !ok {
		return
	}
	mandate, err := h.svc.OfferMandate(r.Context(), actor, api.RequestID(r.Context()), r.PathValue("tin"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, mandate)
}

func (h handler) handleMandates(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		h.handleMandateOffer(w, r)
		return
	}
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	actor, ok := principalFrom(w, r)
	if !ok {
		return
	}
	list, err := h.svc.ListMandates(r.Context(), actor, api.RequestID(r.Context()), r.PathValue("tin"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, list)
}

func (h handler) handleMandateGet(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	actor, ok := principalFrom(w, r)
	if !ok {
		return
	}
	mandate, err := h.svc.GetMandate(r.Context(), actor, api.RequestID(r.Context()),
		r.PathValue("tin"), r.PathValue("mandate"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, mandate)
}

func (h handler) handleMandateAction(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, req, ok := decodeOptionalAction[MandateActionRequest](w, r)
		if !ok {
			return
		}
		mandate, err := h.svc.MandateAction(r.Context(), actor, api.RequestID(r.Context()),
			r.PathValue("tin"), r.PathValue("mandate"), action, req)
		if err != nil {
			writeError(w, r, err)
			return
		}
		writeJSON(w, mandate)
	}
}
