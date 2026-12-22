package registration

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
)

func (h handler) handleSecondary(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		actor, ok := principalFrom(w, r)
		if !ok {
			return
		}
		result, err := h.svc.readSecondary(r.Context(), actor, api.RequestID(r.Context()), r.PathValue("tin"), nil)
		writeSecondary(w, r, result, err)
		return
	}
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, r, allowGetPost)
		return
	}
	actor, p, ok := decodeAction[secondaryProposal](w, r)
	if !ok {
		return
	}
	out, err := h.svc.changeSecondary(r.Context(), secondaryCommand{actor: actor, requestID: api.RequestID(r.Context()), tin: r.PathValue("tin"), proposal: p})
	writeSecondary(w, r, out, err)
}

func (h handler) secondaryDecision(decision string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, req, ok := decodeAction[secondaryReview](w, r)
		if !ok {
			return
		}
		out, err := h.svc.changeSecondary(r.Context(), secondaryCommand{actor: actor, requestID: api.RequestID(r.Context()), tin: r.PathValue("tin"), reference: r.PathValue("request"), decision: decision, revision: req.Revision})
		writeSecondary(w, r, out, err)
	}
}

func (h handler) handleSecondaryLookup(w http.ResponseWriter, r *http.Request) {
	actor, key, ok := decodeAction[secondaryKey](w, r)
	if !ok {
		return
	}
	result, err := h.svc.readSecondary(r.Context(), actor, api.RequestID(r.Context()), "", &key)
	writeSecondary(w, r, result, err)
}

func writeSecondary(w http.ResponseWriter, r *http.Request, result any, err error) {
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, result)
}
