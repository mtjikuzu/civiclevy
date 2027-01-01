package payments

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

const planSimulationAccessDescription = "The taxpayer owner, a currently mandated applicant or an officer with manage_payments may simulate a plan. Unrelated callers receive 404."

type planSimulationHandler struct {
	svc *PlanSimulationService
}

// NewPlanSimulationHandler exposes a plan simulation for one account.
func NewPlanSimulationHandler(svc *PlanSimulationService) http.Handler {
	h := planSimulationHandler{svc: svc}
	mux := httproute.NewMux()
	var roles []string
	if svc != nil && svc.pack != nil {
		roles = svc.pack.Permissions[PermissionManagePayments]
	}
	mux.Handle(PlanSimulationsPath, h.serve, httproute.POST(planApplicantAccess(roles, planSimulationAccessDescription)))
	mux.HandleUnattended("/", func(w http.ResponseWriter, r *http.Request) {
		api.WriteErrorProblem(w, r, domain.ErrNotFound)
	})
	return mux
}

func (h planSimulationHandler) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		api.WriteProblem(w, r, api.Problem{
			Status: http.StatusMethodNotAllowed, Title: http.StatusText(http.StatusMethodNotAllowed),
			Instance: api.RequestID(r.Context()),
		})
		return
	}
	actor, ok := auth.PrincipalFrom(r.Context())
	if !ok {
		api.WriteProblem(w, r, api.Problem{
			Type: api.TypeBlank, Title: http.StatusText(http.StatusUnauthorized),
			Status: http.StatusUnauthorized, Detail: api.SafeDetail(http.StatusUnauthorized),
			Instance: api.RequestID(r.Context()),
		})
		return
	}
	var req PlanSimulationRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	simulation, err := h.svc.Simulate(r.Context(), actor, r.PathValue("account"), req)
	if err != nil {
		writePlanSimulationError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(simulation)
}

func writePlanSimulationError(w http.ResponseWriter, r *http.Request, err error) {
	var validation *planValidationError
	if errors.As(err, &validation) {
		api.WriteProblem(w, r, api.Problem{
			Type: api.TypeBlank, Title: http.StatusText(http.StatusUnprocessableEntity),
			Status: http.StatusUnprocessableEntity, Detail: api.SafeDetail(http.StatusUnprocessableEntity),
			Instance: api.RequestID(r.Context()), Errors: validation.Issues,
		})
		return
	}
	api.WriteErrorProblem(w, r, err)
}
