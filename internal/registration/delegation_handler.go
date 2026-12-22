package registration

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
)

func (h handler) handleDelegated(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		method := http.MethodPost
		if action == delegatedView || action == delegatedHistory {
			method = http.MethodGet
		}
		if r.Method != method {
			writeMethodNotAllowed(w, r, method)
			return
		}
		actor, ok := principalFrom(w, r)
		if !ok {
			return
		}
		in := delegatedCommand{delegation: delegation{Mandate: r.PathValue("mandate"), TIN: r.PathValue("tin"), Action: action, actor: actor, requestID: api.RequestID(r.Context())}}
		if err := decodeDelegated(r, &in); err != nil {
			writeError(w, r, err)
			return
		}
		out, err := h.svc.delegatedAction(r.Context(), in)
		if err != nil {
			writeError(w, r, err)
			return
		}
		writeJSON(w, out)
	}
}

func decodeDelegated(r *http.Request, in *delegatedCommand) error {
	switch in.Action {
	case delegatedView, delegatedHistory:
		in.Types = []string{r.PathValue("type")}
	case delegatedRequest:
		return api.DecodeJSON(r, &in.request)
	case delegatedWithdrawal:
		in.reference = r.PathValue("reference")
		return api.DecodeJSON(r, &in.withdrawal)
	case delegatedAmendment:
		return api.DecodeJSON(r, &in.amendment)
	}
	return nil
}
