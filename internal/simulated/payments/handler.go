package payments

import (
	"encoding/json"
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// The intake endpoint is available only in the explicitly selected simulation mode.
const (
	Path          = "/api/v1/simulated-payments/messages"
	ModeEnv       = "CIVICLEVY_PAYMENTS_MODE"
	ModeSimulated = "simulated"
)

// NewHandler checks mode and role even on a replay of an earlier request.
func NewHandler(st *store.Store, c clock.Clock, scale int, mode string) http.Handler {
	s := sender{st: st, clock: c, scale: scale}
	post := idempotency.New(st).Handler(http.HandlerFunc(s.post))
	mux := httproute.NewMux()
	mux.Handle(Path, func(w http.ResponseWriter, r *http.Request) {
		actor, _ := auth.PrincipalFrom(r.Context())
		switch {
		case r.Method != http.MethodPost:
			w.Header().Set("Allow", http.MethodPost)
			api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed})
		case mode != ModeSimulated:
			api.WriteErrorProblem(w, r, domain.NewForbidden(domain.ReasonSimulatedSenderDisabled, "/", "The simulated Payments sender is disabled."))
		case actor.ID == "" || !actor.HasRole(auth.RoleService):
			api.WriteErrorProblem(w, r, domain.NewForbidden(domain.ReasonRoleMissing, "/roles", "A service principal is required."))
		case st == nil:
			api.WriteErrorProblem(w, r, domain.ErrUnavailable)
		default:
			post.ServeHTTP(w, r)
		}
	}, httproute.POST(httproute.Access{
		Roles: []string{string(auth.RoleService)}, Ownership: "none", Office: "none", RequiresPrincipal: true,
		Description: "Only a service principal can send simulated Payments messages.",
	}))
	return mux
}

func (s sender) post(w http.ResponseWriter, r *http.Request) {
	var in json.RawMessage
	if err := api.DecodeJSON(r, &in); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	message, issues, err := BuildMessage(in, s.scale)
	if err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	if len(issues) > 0 {
		api.WriteProblem(w, r, api.Problem{
			Status: http.StatusUnprocessableEntity, Detail: api.SafeDetail(http.StatusUnprocessableEntity),
			Instance: api.RequestID(r.Context()), Errors: issues,
		})
		return
	}
	id, err := s.enqueue(r.Context(), message)
	if err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]string{"event_id": id})
}
