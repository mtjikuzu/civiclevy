package registration

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
)

func (h handler) handleRelocation(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeAction[RelocationRequest](w, r)
	if !ok {
		return
	}
	c, err := h.svc.RequestRelocation(r.Context(), principal, api.RequestID(r.Context()), r.PathValue("tin"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, c)
}

func (h handler) handleAuthorityTransfer(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeAction[AuthorityTransferRequest](w, r)
	if !ok {
		return
	}
	req.Tin = r.PathValue("tin")
	c, err := h.svc.RequestAuthorityTransfer(r.Context(), principal, api.RequestID(r.Context()), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, c)
}

func (h handler) handleSegmentChange(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeAction[SegmentChangeRequest](w, r)
	if !ok {
		return
	}
	c, err := h.svc.ChangeSegment(r.Context(), principal, api.RequestID(r.Context()), r.PathValue("tin"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, c)
}

func (h handler) handleTaxpayerTransfers(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	principal, ok := principalFrom(w, r)
	if !ok {
		return
	}
	view, err := h.svc.ListTransferCases(r.Context(), principal, r.PathValue("tin"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, view)
}

func (h handler) handleSupervisorTransferQueue(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	principal, ok := principalFrom(w, r)
	if !ok {
		return
	}
	cases, err := h.svc.SupervisorTransferQueue(r.Context(), principal, api.RequestID(r.Context()))
	if err != nil {
		writeError(w, r, err)
		return
	}
	if cases == nil {
		cases = []TransferCase{}
	}
	writeJSON(w, cases)
}
