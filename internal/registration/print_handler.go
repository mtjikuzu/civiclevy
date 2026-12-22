package registration

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

func (h handler) printRoutes(mux *httproute.Mux) {
	const path = "/api/v1/print-queue"
	access := httproute.Access{Roles: []string{accessRoleMaker, accessRoleChecker, accessRoleSupervisor}, Ownership: accessOfficeOwn, Office: accessOfficeOwn, RequiresPrincipal: true, Description: "Makers, checkers and supervisors may handle letters only in their assigned active office."}
	mux.Handle(path, h.readLetters, httproute.GET(access))
	mux.Handle(path+"/{reference}", h.readLetters, httproute.GET(access))
	mux.Handle(path+"/{reference}/printed", h.markPrinted, httproute.POST(access))
}

func (h handler) readLetters(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	actor, ok := principalFrom(w, r)
	if !ok {
		return
	}
	ref := r.PathValue("reference")
	items, pdf, err := h.svc.readLetters(r.Context(), actor, api.RequestID(r.Context()), ref)
	if err != nil {
		writeError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	if ref == "" {
		writeJSON(w, items)
		return
	}
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", `attachment; filename="letter-`+ref+`.pdf"`)
	_, _ = w.Write(pdf)
}

func (h handler) markPrinted(w http.ResponseWriter, r *http.Request) {
	actor, req, ok := decodeAction[printRequest](w, r)
	if !ok {
		return
	}
	item, err := h.svc.markPrinted(r.Context(), actor, api.RequestID(r.Context()), r.PathValue("reference"), req.Batch)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, item)
}
