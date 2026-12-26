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

// Review clearance paths served by filing.NewReviewClearanceHandler.
const (
	ObligationReviewClearancesPath = "/api/v1/obligations/{obligation}/review-clearances"
	ReturnReviewClearancesPath     = "/api/v1/returns/{return}/review-clearances"
)

var reviewClearanceAccess = httproute.Access{
	Roles: []string{
		string(auth.RoleAuditor), string(auth.RoleChecker),
		string(auth.RoleCommissioner), string(auth.RoleMaker),
		string(auth.RoleService), string(auth.RoleSupervisor),
	},
	Ownership:         accessNoneValue,
	Office:            accessStaffScopeValue,
	RequiresPrincipal: true,
	Description:       "An officer with an assigned active office may clear a review flag on an obligation or return in their office and segment with a reason and an optional linked return. A caller without an officer role receives 403 role_missing; an unassigned or out-of-scope office receives 403 office_scope; an unknown subject receives 404; a subject with no review flag receives 409 invalid_state; a missing reason receives 422 reason_required.",
}

type reviewClearanceHandler struct {
	service *ReviewClearanceService
}

// NewReviewClearanceHandler serves obligation and return review clearances over
// the Filing schema store.
func NewReviewClearanceHandler(st *store.Store, pack *countrypack.Pack,
	c clock.Clock,
) http.Handler {
	h := reviewClearanceHandler{service: NewReviewClearanceService(st, pack, c)}
	mux := httproute.NewMux()
	mux.Handle(ObligationReviewClearancesPath, h.handleObligation,
		httproute.POST(reviewClearanceAccess))
	mux.Handle(ReturnReviewClearancesPath, h.handleReturn,
		httproute.POST(reviewClearanceAccess))
	mux.HandleUnattended("/", h.handleNotFound)
	return mux
}

func (h reviewClearanceHandler) handleObligation(w http.ResponseWriter, r *http.Request) {
	if !requireRequestMethod(w, r, http.MethodPost) {
		return
	}
	actor, ok := requestPrincipal(w, r)
	if !ok {
		return
	}
	in, ok := decodeReviewClearance(w, r)
	if !ok {
		return
	}
	view, err := h.service.ClearObligation(r.Context(), actor, r.PathValue("obligation"), in)
	writeReviewClearance(w, r, view, err)
}

func (h reviewClearanceHandler) handleReturn(w http.ResponseWriter, r *http.Request) {
	if !requireRequestMethod(w, r, http.MethodPost) {
		return
	}
	actor, ok := requestPrincipal(w, r)
	if !ok {
		return
	}
	in, ok := decodeReviewClearance(w, r)
	if !ok {
		return
	}
	view, err := h.service.ClearReturn(r.Context(), actor, r.PathValue("return"), in)
	writeReviewClearance(w, r, view, err)
}

func decodeReviewClearance(w http.ResponseWriter, r *http.Request) (ReviewClearanceInput, bool) {
	var in ReviewClearanceInput
	if err := api.DecodeJSON(r, &in); err != nil {
		api.WriteErrorProblem(w, r, err)
		return ReviewClearanceInput{}, false
	}
	return in, true
}

func writeReviewClearance(w http.ResponseWriter, r *http.Request,
	view ReviewClearanceView, err error,
) {
	if err != nil {
		writeRequestError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (h reviewClearanceHandler) handleNotFound(w http.ResponseWriter, r *http.Request) {
	api.WriteProblem(w, r, api.Problem{
		Type:     api.TypeBlank,
		Title:    http.StatusText(http.StatusNotFound),
		Status:   http.StatusNotFound,
		Detail:   api.SafeDetail(http.StatusNotFound),
		Instance: api.RequestID(r.Context()),
	})
}
