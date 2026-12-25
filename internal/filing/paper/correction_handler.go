package paper

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

var intakeCorrectionAccess = httproute.Access{
	Roles:             []string{RoleIntakeOfficer},
	Ownership:         accessNone,
	Office:            accessStaffScope,
	SeparationOfDuty:  false,
	RequiresPrincipal: true,
	Description:       "An intake officer whose active office and segment cover the paper document may propose correcting its period, branch or attachments. A caller without the intake_officer role receives 403 role_missing; an out-of-scope office or segment receives 403 office_scope.",
}

func (h handler) handleIntakeCorrection(w http.ResponseWriter, r *http.Request) {
	if !requirePaperMethod(w, r, http.MethodPost, http.MethodPost) {
		return
	}
	actor, ok := paperPrincipal(w, r)
	if !ok {
		return
	}
	var in IntakeCorrectionInput
	if err := api.DecodeJSON(r, &in); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	view, err := h.service.ProposeIntakeCorrection(r.Context(), actor,
		r.PathValue("document"), in)
	if err != nil {
		writePaperResult(w, r, http.StatusCreated, nil, err)
		return
	}
	w.Header().Set("Location", "/api/v1/filing-requests/"+view.Reference)
	writeJSON(w, http.StatusCreated, view)
}
