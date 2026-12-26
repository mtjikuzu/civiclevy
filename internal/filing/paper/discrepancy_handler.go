package paper

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

// Supervisor review routes for double capture.
const (
	CaptureDiscrepanciesPath = "/api/v1/paper-documents/{document}/discrepancies"
	CaptureResolutionPath    = "/api/v1/capture-discrepancies/{id}/resolution"
)

var discrepancyAccess = httproute.Access{
	Roles:             []string{RoleCaptureSupervisor},
	Ownership:         accessNone,
	Office:            accessStaffScope,
	SeparationOfDuty:  true,
	RequiresPrincipal: true,
	Description:       "Only a capture supervisor in the document's office and segment who keyed neither pass may review differences. Either contributor receives 403 separation_of_duties, other roles receive 403 role_missing and an out-of-scope supervisor receives 403 office_scope.",
}

func (h handler) handleDiscrepancies(w http.ResponseWriter, r *http.Request) {
	if !requirePaperMethod(w, r, http.MethodGet, http.MethodGet) {
		return
	}
	actor, ok := paperPrincipal(w, r)
	if !ok {
		return
	}
	view, err := h.service.Discrepancies(r.Context(), actor, r.PathValue("document"))
	writePaperResult(w, r, http.StatusOK, view, err)
}

func (h handler) handleResolution(w http.ResponseWriter, r *http.Request) {
	if !requirePaperMethod(w, r, http.MethodPost, http.MethodPost) {
		return
	}
	actor, ok := paperPrincipal(w, r)
	if !ok {
		return
	}
	var in CaptureResolutionInput
	if err := api.DecodeJSON(r, &in); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	view, err := h.service.ResolveDiscrepancy(r.Context(), actor, r.PathValue("id"), in)
	writePaperResult(w, r, http.StatusOK, view, err)
}
