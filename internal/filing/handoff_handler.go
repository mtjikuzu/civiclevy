package filing

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Liability handoff paths served by filing.NewHandoffHandler.
const (
	LiabilityHandoffsPath     = "/api/v1/liability-handoffs/{handoff}"
	LiabilityHandoffRetryPath = "/api/v1/liability-handoffs/{handoff}/retry"
)

var handoffReadAccess = httproute.Access{
	Roles: []string{
		string(auth.RoleAuditor), string(auth.RoleChecker),
		string(auth.RoleCommissioner), string(auth.RoleMaker),
		string(auth.RoleService), string(auth.RoleSupervisor),
	},
	Ownership:         accessNoneValue,
	Office:            accessStaffScopeValue,
	RequiresPrincipal: true,
	Description:       "An officer with an active office in the registration's office and segment may read a liability handoff with its state, refusal reason, age and stalled flag. A caller without an officer role receives 403 role_missing; an unassigned office receives 403 office_scope; a handoff outside the caller's scope or missing receives 404.",
}

var handoffRetryAccess = httproute.Access{
	Roles:             []string{string(auth.RoleSupervisor)},
	Ownership:         accessNoneValue,
	Office:            accessStaffScopeValue,
	RequiresPrincipal: true,
	Description:       "A supervisor whose active office is in the registration's office and segment may retry a refused liability handoff under the same handoff reference and business references. A caller without the supervisor role receives 403 role_missing; an unassigned office receives 403 office_scope; a handoff outside the caller's scope or missing receives 404; a handoff not in refused answers 409 handoff_not_refused.",
}

type handoffHandler struct {
	service *HandoffService
}

// NewHandoffHandler serves liability handoff reads and supervisor retries over
// the Filing schema store.
func NewHandoffHandler(st *store.Store, pack *countrypack.Pack, c clock.Clock) http.Handler {
	h := handoffHandler{service: NewHandoffService(st, pack, c)}
	mux := httproute.NewMux()
	mux.Handle(LiabilityHandoffsPath, h.handleGet, httproute.GET(handoffReadAccess))
	retry := idempotency.New(st).Handler(http.HandlerFunc(h.handleRetry))
	mux.Handle(LiabilityHandoffRetryPath, retry.ServeHTTP, httproute.POST(handoffRetryAccess))
	mux.HandleUnattended("/", h.handleNotFound)
	return mux
}

func (h handoffHandler) handleGet(w http.ResponseWriter, r *http.Request) {
	if !requireRequestMethod(w, r, http.MethodGet) {
		return
	}
	actor, ok := requestPrincipal(w, r)
	if !ok {
		return
	}
	view, err := h.service.Get(r.Context(), actor, r.PathValue("handoff"))
	writeHandoffResult(w, r, view, err)
}

func (h handoffHandler) handleRetry(w http.ResponseWriter, r *http.Request) {
	if !requireRequestMethod(w, r, http.MethodPost) {
		return
	}
	actor, ok := requestPrincipal(w, r)
	if !ok {
		return
	}
	view, err := h.service.Retry(r.Context(), actor, r.PathValue("handoff"))
	writeHandoffResult(w, r, view, err)
}

func writeHandoffResult(w http.ResponseWriter, r *http.Request, view LiabilityHandoffView, err error) {
	if err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (h handoffHandler) handleNotFound(w http.ResponseWriter, r *http.Request) {
	api.WriteProblem(w, r, api.Problem{
		Type:     api.TypeBlank,
		Title:    http.StatusText(http.StatusNotFound),
		Status:   http.StatusNotFound,
		Detail:   api.SafeDetail(http.StatusNotFound),
		Instance: api.RequestID(r.Context()),
	})
}
