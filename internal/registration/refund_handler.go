package registration

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
)

func (h handler) handleRefundProposal(w http.ResponseWriter, r *http.Request) {
	actor, p, ok := decodeAction[refundProposal](w, r)
	if ok {
		h.runRefund(w, r, refundCommand{actor: actor, proposal: p})
	}
}

func (h handler) handleRefundApproval(w http.ResponseWriter, r *http.Request) {
	actor, p, ok := decodeAction[accreditationDecision](w, r)
	if ok {
		h.runRefund(w, r, refundCommand{actor: actor, proposal: refundProposal{Revision: p.Revision}, request: r.PathValue("request")})
	}
}

func (h handler) runRefund(w http.ResponseWriter, r *http.Request, c refundCommand) {
	c.ref = r.PathValue("reference")
	c.requestID = api.RequestID(r.Context())
	out, err := h.svc.changeRefund(r.Context(), c)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, out)
}

func (h handler) handleRefundStatus(w http.ResponseWriter, r *http.Request) {
	actor, ok := principalFrom(w, r)
	if !ok {
		return
	}
	serial := r.PathValue("serial")
	state, err := h.svc.refundStatus(r.Context(), actor, api.RequestID(r.Context()), serial)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, map[string]string{"serial": serial, "state": state})
}
