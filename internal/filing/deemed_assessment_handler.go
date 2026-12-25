package filing

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Deemed assessment paths served by filing.NewDeemedAssessmentHandler.
const (
	DeemedBaselinePath             = "/api/v1/obligations/{obligation}/deemed-baseline"
	DeemedAssessmentsPath          = "/api/v1/deemed-assessments"
	DeemedAssessmentPath           = "/api/v1/deemed-assessments/{id}"
	DeemedAssessmentSubmissionPath = "/api/v1/deemed-assessments/{id}/submission"
)

var deemedBaselineAccess = httproute.Access{
	Roles: []string{
		string(auth.RoleEnforcementOfficer), string(auth.RoleEnforcementManager),
	},
	Ownership:         accessNoneValue,
	Office:            accessStaffScopeValue,
	RequiresPrincipal: true,
	Description:       "An enforcement officer or enforcement manager whose active office is in the obligation's office and segment scope. A caller without an enforcement role receives 403 role_missing; an out-of-scope office receives 403 office_scope.",
}

var deemedOfficerAccess = httproute.Access{
	Roles:             []string{string(auth.RoleEnforcementOfficer)},
	Ownership:         accessNoneValue,
	Office:            accessStaffScopeValue,
	RequiresPrincipal: true,
	Description:       "An enforcement officer whose active office is in the obligation's office and segment scope. A caller without the enforcement officer role receives 403 role_missing; an out-of-scope office receives 403 office_scope.",
}

type deemedAssessmentHandler struct {
	svc *DeemedAssessmentService
}

// NewDeemedAssessmentHandler serves deemed assessment baselines, drafts and
// submissions over the Filing schema store.
func NewDeemedAssessmentHandler(st *store.Store, pack *countrypack.Pack,
	c clock.Clock,
) http.Handler {
	h := deemedAssessmentHandler{svc: NewDeemedAssessmentService(st, pack, c)}
	mux := httproute.NewMux()
	mux.Handle(DeemedBaselinePath, h.handleBaseline, httproute.GET(deemedBaselineAccess))
	mux.Handle(DeemedAssessmentsPath, h.handleCreate, httproute.POST(deemedOfficerAccess))
	mux.Handle(DeemedAssessmentPath, h.handleUpdate, httproute.PUT(deemedOfficerAccess))
	mux.Handle(DeemedAssessmentSubmissionPath, h.handleSubmit,
		httproute.POST(deemedOfficerAccess))
	mux.HandleUnattended("/", h.handleNotFound)
	return mux
}

func (h deemedAssessmentHandler) handleBaseline(w http.ResponseWriter, r *http.Request) {
	if !requireGet(w, r) {
		return
	}
	actor, ok := requestPrincipal(w, r)
	if !ok {
		return
	}
	view, err := h.svc.Baseline(r.Context(), actor, r.PathValue("obligation"))
	writeDeemedResult(w, r, http.StatusOK, view, err)
}

func (h deemedAssessmentHandler) handleCreate(w http.ResponseWriter, r *http.Request) {
	if !requireRequestMethod(w, r, http.MethodPost) {
		return
	}
	actor, ok := requestPrincipal(w, r)
	if !ok {
		return
	}
	var in DeemedAssessmentCreateInput
	if err := api.DecodeJSON(r, &in); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	view, err := h.svc.Create(r.Context(), actor, in)
	if err != nil {
		writeRequestError(w, r, err)
		return
	}
	w.Header().Set("Location", DeemedAssessmentsPath+"/"+view.Reference)
	writeJSON(w, http.StatusCreated, view)
}

func (h deemedAssessmentHandler) handleUpdate(w http.ResponseWriter, r *http.Request) {
	if !requireRequestMethod(w, r, http.MethodPut) {
		return
	}
	actor, ok := requestPrincipal(w, r)
	if !ok {
		return
	}
	var in DeemedAssessmentUpdateInput
	if err := api.DecodeJSON(r, &in); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	view, err := h.svc.Update(r.Context(), actor, r.PathValue("id"), in)
	if err != nil {
		writeRequestError(w, r, err)
		return
	}
	writeDeemedResult(w, r, http.StatusOK, view, nil)
}

func (h deemedAssessmentHandler) handleSubmit(w http.ResponseWriter, r *http.Request) {
	if !requireRequestMethod(w, r, http.MethodPost) {
		return
	}
	actor, ok := requestPrincipal(w, r)
	if !ok {
		return
	}
	if !allowEmptyObjectBody(w, r) {
		return
	}
	view, err := h.svc.Submit(r.Context(), actor, r.PathValue("id"))
	writeDeemedResult(w, r, http.StatusOK, view, err)
}

func writeDeemedResult(w http.ResponseWriter, r *http.Request, status int, body any, err error) {
	if err != nil {
		writeRequestError(w, r, err)
		return
	}
	writeJSON(w, status, body)
}

func (h deemedAssessmentHandler) handleNotFound(w http.ResponseWriter, r *http.Request) {
	api.WriteProblem(w, r, api.Problem{
		Type:     api.TypeBlank,
		Title:    http.StatusText(http.StatusNotFound),
		Status:   http.StatusNotFound,
		Detail:   api.SafeDetail(http.StatusNotFound),
		Instance: api.RequestID(r.Context()),
	})
}
