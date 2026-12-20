package registration

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
)

func (h handler) handleRecordArchiveReceipt(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeAction[RecordArchiveReceiptRequest](w, r)
	if !ok {
		return
	}
	receipt, err := h.svc.RecordArchiveReceipt(r.Context(), principal, api.RequestID(r.Context()),
		r.PathValue("reference"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, receipt)
}
