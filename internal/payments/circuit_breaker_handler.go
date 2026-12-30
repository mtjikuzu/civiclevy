package payments

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

var circuitBreakerAccess = httproute.Access{
	Roles: []string{string(auth.RoleCommissioner)}, Ownership: accessNone, Office: accessNone,
	RequiresPrincipal: true,
	Description:       "A commissioner raises and lists refund circuit breakers and asks to lift one. Lifting needs a second commissioner.",
}

var circuitBreakerDecisionAccess = httproute.Access{
	Roles: []string{string(auth.RoleCommissioner)}, Ownership: accessNone, Office: accessNone,
	SeparationOfDuty: true, RequiresPrincipal: true,
	Description: "A commissioner other than the one who asked to lift decides a circuit breaker lift. The requester receives 403 maker_is_approver.",
}

type circuitBreakerHandler struct {
	svc *CircuitBreakerService
}

// NewCircuitBreakerHandler exposes refund circuit breaker raise, list, lift request and lift decision.
func NewCircuitBreakerHandler(svc *CircuitBreakerService) http.Handler {
	h := circuitBreakerHandler{svc: svc}
	mux := httproute.NewMux()
	mux.Handle(RefundCircuitBreakersPath, h.collection,
		httproute.POST(circuitBreakerAccess), httproute.GET(circuitBreakerAccess))
	mux.Handle(RefundCircuitBreakerLiftPath, h.lift, httproute.POST(circuitBreakerAccess))
	mux.Handle(RefundCircuitBreakerLiftDecisionPath, h.decision,
		httproute.POST(circuitBreakerDecisionAccess))
	mux.HandleUnattended("/", func(w http.ResponseWriter, r *http.Request) {
		api.WriteErrorProblem(w, r, domain.ErrNotFound)
	})
	return mux
}

func (h circuitBreakerHandler) prepare(w http.ResponseWriter, r *http.Request,
	method string, read bool,
) (auth.Principal, bool) {
	w.Header().Set(refundCacheControl, refundCacheControlNoStore)
	if r.Method != method {
		w.Header().Set("Allow", method)
		api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed})
		return auth.Principal{}, false
	}
	actor, _ := auth.PrincipalFrom(r.Context())
	if actor.ID == "" {
		api.WriteErrorProblem(w, r, domain.ErrUnauthorized)
		return auth.Principal{}, false
	}
	if h.svc == nil || h.svc.ready() != nil {
		api.WriteErrorProblem(w, r, domain.ErrUnavailable)
		return auth.Principal{}, false
	}
	if !breakerCommissioner(actor) {
		err := commissionerRequiredError()
		api.WriteErrorProblem(w, r, h.svc.refuse(r.Context(), actor, circuitBreakerTargetKind, read, err))
		return auth.Principal{}, false
	}
	return actor, true
}

func (h circuitBreakerHandler) collection(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		h.list(w, r)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost+", "+http.MethodGet)
		api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed})
		return
	}
	actor, ok := h.prepare(w, r, http.MethodPost, false)
	if !ok {
		return
	}
	var req CircuitBreakerRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	breaker, err := h.svc.Raise(r.Context(), actor, req)
	if err != nil {
		writePayoutError(w, r, h.svc.refuse(r.Context(), actor, circuitBreakerTargetKind, false, err))
		return
	}
	writePayoutJSON(w, http.StatusCreated, breaker)
}

func (h circuitBreakerHandler) list(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r, http.MethodGet, true)
	if !ok {
		return
	}
	breakers, err := h.svc.List(r.Context(), actor)
	if err != nil {
		writePayoutError(w, r, h.svc.refuse(r.Context(), actor, circuitBreakerListTarget, true, err))
		return
	}
	writePayoutJSON(w, http.StatusOK, breakers)
}

func (h circuitBreakerHandler) lift(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r, http.MethodPost, false)
	if !ok {
		return
	}
	reference := r.PathValue("breaker")
	breaker, err := h.svc.RequestLift(r.Context(), actor, reference)
	if err != nil {
		writePayoutError(w, r, h.svc.refuse(r.Context(), actor, reference, false, err))
		return
	}
	writePayoutJSON(w, http.StatusOK, breaker)
}

func (h circuitBreakerHandler) decision(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r, http.MethodPost, false)
	if !ok {
		return
	}
	var req CircuitBreakerDecisionRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	reference := r.PathValue("breaker")
	breaker, err := h.svc.DecideLift(r.Context(), actor, reference, req)
	if err != nil {
		writePayoutError(w, r, h.svc.refuse(r.Context(), actor, reference, false, err))
		return
	}
	writePayoutJSON(w, http.StatusOK, breaker)
}
