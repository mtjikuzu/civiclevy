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
	planOwnerAccessDescription = "The taxpayer owner, an applicant with a current mandate for the taxpayer, or Payments staff may request, submit, read or withdraw a plan. Another applicant receives 404."
)

var planOwnerAccess = httproute.Access{
	Roles: []string{}, Ownership: accessOwnerOrStaff, Office: accessNone,
	RequiresPrincipal: true, Description: planOwnerAccessDescription,
}

var planListAccess = httproute.Access{
	Roles: []string{}, Ownership: accessOwnerOrStaff, Office: accessNone,
	RequiresPrincipal: true,
	Description: "The taxpayer owner, an agent with a current request_plan mandate for the taxpayer, " +
		"or Payments staff may list a taxpayer's plans. Another applicant receives 404.",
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
	if svc != nil {
		db = svc.store
	}
	// A plan request repeated with the same idempotency key replays the stored
	// answer and leaves exactly one plan.
	create := idempotency.New(db).Handler(http.HandlerFunc(h.handleCreate))
	mux := httproute.NewMux()
	mux.Handle(PlansPath, create.ServeHTTP, httproute.POST(planOwnerAccess))
	mux.Handle(TaxpayerPlansPath, h.handleList, httproute.GET(planListAccess))
	mux.Handle(PlanPath, h.handleGet, httproute.GET(planOwnerAccess))
	mux.Handle(PlanSubmissionPath, h.handleSubmit, httproute.POST(planOwnerAccess))
	mux.Handle(PlanDecisionPath, h.handleDecision, httproute.POST(planDecisionAccess))
	mux.Handle(PlanWithdrawalPath, h.handleWithdraw, httproute.POST(planOwnerAccess))
	mux.Handle(PlanTerminationsPath, h.handleProposeTermination,
		httproute.POST(planTerminationProposeAccess))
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

func (h planHandler) handleCreate(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r, http.MethodPost)
	if !ok {
		return
	}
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
