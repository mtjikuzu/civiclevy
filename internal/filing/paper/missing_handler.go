package paper

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

var paperDocumentDiscardAccess = httproute.Access{
	Roles:             []string{RoleDispatchOfficer},
	Ownership:         accessNone,
	Office:            accessStaffScope,
	SeparationOfDuty:  false,
	RequiresPrincipal: true,
	Description:       "A dispatch officer whose active office and segment cover a missing paper document may discard it once another return version stands for the period. A caller without the dispatch_officer role receives 403 role_missing; an unassigned or out-of-scope office receives 403 office_scope; a missing document receives 404; a document not in missing answers 409 invalid_state at /state; with no other standing version for the period the reply is 409 discard_requires_other_version at /obligation.",
}

func (h handler) handleDiscardDocument(w http.ResponseWriter, r *http.Request) {
	if !requirePaperMethod(w, r, http.MethodPost, http.MethodPost) {
		return
	}
	actor, ok := paperPrincipal(w, r)
	if !ok {
		return
	}
	if !allowEmptyObjectBody(w, r) {
		return
	}
	view, err := h.service.DiscardDocument(r.Context(), actor, r.PathValue("document"))
	writePaperResult(w, r, http.StatusOK, view, err)
}
