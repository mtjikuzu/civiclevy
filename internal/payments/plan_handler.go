package payments

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
)

const (
	planOwnerAccessDescription = "The taxpayer owner, a currently mandated applicant or an officer with manage_payments may request, submit, read or withdraw a plan. Unrelated callers receive 404."
	planListAccessDescription  = "The taxpayer owner, an agent with a current request_plan mandate or an officer with manage_payments may list the taxpayer's plans. Unrelated callers receive 404."
)

func planApplicantAccess(roles []string, description string) httproute.Access {
	return httproute.Access{
		Roles:     append([]string{string(auth.RoleApplicant)}, roles...),
		Ownership: accessOwnerOrStaff, Office: accessNone,
		RequiresPrincipal: true, Description: description,
	}
}

const planDecisionAccessDescription = "An officer holding the next banded-review role decides a plan awaiting approval. The requester, including the officer who requested the plan, receives 403 maker_is_approver and a caller outside the review role receives 403 role_not_in_band."

var planDecisionAccess = httproute.Access{
	Roles: []string{}, Ownership: accessNone, Office: accessNone,
	SeparationOfDuty: true, RequiresPrincipal: true,
	Description: planDecisionAccessDescription,
}

type planHandler struct {
	svc *PlanService
}

// NewPlanHandler exposes plan request, submission, read, decision and withdrawal.
func NewPlanHandler(svc *PlanService) http.Handler {
	h := planHandler{svc: svc}
	var db *Store
	var roles []string
	if svc != nil {
		db = svc.store
		if svc.pack != nil {
			roles = svc.pack.Permissions[PermissionManagePayments]
		}
	}
	owner := planApplicantAccess(roles, planOwnerAccessDescription)
	list := planApplicantAccess(roles, planListAccessDescription)
	propose := planTerminationProposeAccess
	propose.Roles = roles
	// A plan request repeated with the same idempotency key replays the stored
	// answer and leaves exactly one plan.
	create := idempotency.New(db).Handler(http.HandlerFunc(h.handleCreate))
	mux := httproute.NewMux()
	mux.Handle(PlansPath, h.guardCreate(create), httproute.POST(owner))
	mux.Handle(TaxpayerPlansPath, h.handleList, httproute.GET(list))
	mux.Handle(PlanPath, h.handleGet, httproute.GET(owner))
	mux.Handle(PlanSubmissionPath, h.handleSubmit, httproute.POST(owner))
	mux.Handle(PlanDecisionPath, h.handleDecision, httproute.POST(planDecisionAccess))
	mux.Handle(PlanWithdrawalPath, h.handleWithdraw, httproute.POST(owner))
	mux.Handle(PlanTerminationsPath, h.handleProposeTermination,
		httproute.POST(propose))
	mux.Handle(PlanTerminationDecisionPath, h.handleTerminationDecision,
		httproute.POST(planTerminationDecisionAccess))
	mux.HandleUnattended("/", func(w http.ResponseWriter, r *http.Request) {
		api.WriteErrorProblem(w, r, domain.ErrNotFound)
	})
	return mux
}

func (h planHandler) prepare(w http.ResponseWriter, r *http.Request,
	method string,
) (auth.Principal, bool) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != method {
		w.Header().Set("Allow", method)
		api.WriteProblem(w, r, api.Problem{
			Status: http.StatusMethodNotAllowed, Title: http.StatusText(http.StatusMethodNotAllowed),
			Instance: api.RequestID(r.Context()),
		})
		return auth.Principal{}, false
	}
	actor, ok := auth.PrincipalFrom(r.Context())
	if !ok {
		api.WriteErrorProblem(w, r, domain.ErrUnauthorized)
		return auth.Principal{}, false
	}
	return actor, true
}

// Check current authority before idempotency can return a stored draft.
func (h planHandler) guardCreate(next http.Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, ok := h.prepare(w, r, http.MethodPost)
		if !ok {
			return
		}
		if h.svc != nil && !actor.HasRole(auth.RoleApplicant) && !hasManagePaymentsRole(actor, h.svc.pack) {
			api.WriteErrorProblem(w, r, domain.ErrNotFound)
			return
		}
		next.ServeHTTP(w, r)
	}
}

func (h planHandler) handleCreate(w http.ResponseWriter, r *http.Request) {
	actor, _ := auth.PrincipalFrom(r.Context())
	var req PlanRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	ctx := r.Context()
	plan, err := h.svc.Create(ctx, actor, api.RequestID(ctx), r.PathValue("account"), req)
	if err != nil {
		writePlanSimulationError(w, r, err)
		return
	}
	w.Header().Set("Location", "/api/v1/plans/"+plan.Reference)
	writePayoutJSON(w, http.StatusCreated, plan)
}

func (h planHandler) handleList(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r, http.MethodGet)
	if !ok {
		return
	}
	ctx := r.Context()
	plans, err := h.svc.ListByTaxpayer(ctx, actor, api.RequestID(ctx), r.PathValue("taxpayer_reference"))
	if err != nil {
		writePlanSimulationError(w, r, err)
		return
	}
	writePayoutJSON(w, http.StatusOK, plans)
}

func (h planHandler) handleGet(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r, http.MethodGet)
	if !ok {
		return
	}
	ctx := r.Context()
	plan, err := h.svc.Get(ctx, actor, api.RequestID(ctx), r.PathValue("plan"))
	if err != nil {
		writePlanSimulationError(w, r, err)
		return
	}
	writePayoutJSON(w, http.StatusOK, plan)
}

func (h planHandler) handleSubmit(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r, http.MethodPost)
	if !ok {
		return
	}
	var req PlanSubmissionRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	ctx := r.Context()
	plan, err := h.svc.Submit(ctx, actor, api.RequestID(ctx), r.PathValue("plan"), req)
	if err != nil {
		writePlanSimulationError(w, r, err)
		return
	}
	writePayoutJSON(w, http.StatusOK, plan)
}

func (h planHandler) handleDecision(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r, http.MethodPost)
	if !ok {
		return
	}
	var req PlanDecisionRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	ctx := r.Context()
	plan, err := h.svc.Decide(ctx, actor, api.RequestID(ctx), r.PathValue("plan"), req)
	if err != nil {
		writePlanSimulationError(w, r, err)
		return
	}
	writePayoutJSON(w, http.StatusOK, plan)
}

func (h planHandler) handleWithdraw(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r, http.MethodPost)
	if !ok {
		return
	}
	var req PlanWithdrawalRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	ctx := r.Context()
	plan, err := h.svc.Withdraw(ctx, actor, api.RequestID(ctx), r.PathValue("plan"), req)
	if err != nil {
		writePlanSimulationError(w, r, err)
		return
	}
	writePayoutJSON(w, http.StatusOK, plan)
}
