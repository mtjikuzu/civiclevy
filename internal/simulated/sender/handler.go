// Package sender shares authenticated intake and durable delivery for simulated senders.
package sender

import (
	"context"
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

// EnqueueFunc commits one envelope through its owning module.
type EnqueueFunc func(context.Context, *store.Store, string, Event) error

// Config binds an intake route to a single source and its message builder.
// Enqueue belongs to the outbox owner and enforces any family switch atomically.
type Config struct {
	Path, Name, Source, Prefix string
	Build                      func([]byte, int) (Outgoing, []api.FieldError, error)
	Enqueue                    EnqueueFunc
	FamilyOf                   func(Outgoing) (string, bool)
}

// Handler checks mode and role even on a replay of an earlier request.
func (cfg Config) Handler(st *store.Store, c clock.Clock, scale int, mode string) http.Handler {
	s := sender{Config: cfg, st: st, clock: c, scale: scale}
	post := idempotency.New(st).Handler(http.HandlerFunc(s.post))
	mux := httproute.NewMux()
	mux.Handle(cfg.Path, func(w http.ResponseWriter, r *http.Request) {
		actor, _ := auth.PrincipalFrom(r.Context())
		switch {
		case r.Method != http.MethodPost:
			w.Header().Set("Allow", http.MethodPost)
			api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed})
		case mode != "simulated":
			api.WriteErrorProblem(w, r, domain.NewForbidden(domain.ReasonSimulatedSenderDisabled, "/", "The simulated "+cfg.Name+" sender is disabled."))
		case actor.ID == "" || !actor.HasRole(auth.RoleService):
			api.WriteErrorProblem(w, r, domain.NewForbidden(domain.ReasonRoleMissing, "/roles", "A service principal is required."))
		case st == nil || cfg.Enqueue == nil:
			api.WriteErrorProblem(w, r, domain.ErrUnavailable)
		default:
			post.ServeHTTP(w, r)
		}
	}, httproute.POST(httproute.Access{
		Roles: []string{string(auth.RoleService)}, Ownership: "none", Office: "none", RequiresPrincipal: true,
		Description: "Only a service principal can send simulated " + cfg.Name + " messages.",
	}))
	return mux
}

func (s sender) post(w http.ResponseWriter, r *http.Request) {
	var in json.RawMessage
	if err := api.DecodeJSON(r, &in); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	message, issues, err := s.Build(in, s.scale)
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
