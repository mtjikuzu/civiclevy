package payments

import (
	"context"
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

const (
	tillSupervisorAccessDescription = "A till supervisor creates tills and prepares cashier sessions; a caller without the till_supervisor role receives 403 role_missing."
	tillCashierAccessDescription    = "The cashier opens and resumes their till session; a caller without the cashier role receives 403 role_missing and a supervisor cannot operate the session they supervised, receiving 403 supervisor_is_cashier."
	tillSuspendAccessDescription    = "The session's cashier suspends the session, and a till supervisor may force-suspend an open session; a caller without an allowed role receives 403 role_missing."
	tillReadAccessDescription       = "The session's cashier reads their session without the float; a till supervisor reads it with the float; other callers receive 403 role_missing."
	tillCloseAccessDescription      = "The session's cashier enters the counted cash and cheques without seeing the expected amount; a caller without the cashier role receives 403 role_missing, a supervisor cannot operate the session they supervised and receives 403 supervisor_is_cashier, and a missing count answers 422 count_required at /counted_cash."
	tillReconcileAccessDescription  = "A till supervisor who is not the cashier reconciles a closed session; a caller without the till_supervisor role receives 403 role_missing and a supervisor who is the cashier receives 403 supervisor_is_cashier."
)

var tillSupervisorAccess = httproute.Access{
	Roles: []string{RoleTillSupervisor}, Ownership: accessNone, Office: accessNone,
	RequiresPrincipal: true, Description: tillSupervisorAccessDescription,
}

var tillCashierAccess = httproute.Access{
	Roles: []string{RoleCashier}, Ownership: accessNone, Office: accessNone,
	SeparationOfDuty: true, RequiresPrincipal: true, Description: tillCashierAccessDescription,
}

var tillSuspendAccess = httproute.Access{
	Roles: []string{RoleCashier, RoleTillSupervisor}, Ownership: accessNone, Office: accessNone,
	RequiresPrincipal: true, Description: tillSuspendAccessDescription,
}

var tillReadAccess = httproute.Access{
	Roles: []string{RoleCashier, RoleTillSupervisor}, Ownership: accessNone, Office: accessNone,
	RequiresPrincipal: true, Description: tillReadAccessDescription,
}

var tillCloseAccess = httproute.Access{
	Roles: []string{RoleCashier}, Ownership: accessNone, Office: accessNone,
	SeparationOfDuty: true, RequiresPrincipal: true, Description: tillCloseAccessDescription,
}

var tillReconcileAccess = httproute.Access{
	Roles: []string{RoleTillSupervisor}, Ownership: accessNone, Office: accessNone,
	SeparationOfDuty: true, RequiresPrincipal: true, Description: tillReconcileAccessDescription,
}

type tillHandler struct {
	svc *TillService
}

// NewTillHandler exposes till creation and the till session lifecycle.
func NewTillHandler(svc *TillService) http.Handler {
	h := tillHandler{svc: svc}
	mux := httproute.NewMux()
	mux.Handle(TillsPath, h.createTill, httproute.POST(tillSupervisorAccess))
	mux.Handle(TillSessionsPath, h.prepareSession, httproute.POST(tillSupervisorAccess))
	mux.Handle(TillSessionOpeningPath, h.openSession, httproute.POST(tillCashierAccess))
	mux.Handle(TillSessionSuspensionPath, h.suspendSession, httproute.POST(tillSuspendAccess))
	mux.Handle(TillSessionResumptionPath, h.resumeSession, httproute.POST(tillCashierAccess))
	mux.Handle(TillSessionClosePath, h.closeSession, httproute.POST(tillCloseAccess))
	mux.Handle(TillSessionReconciliationPath, h.reconcileSession, httproute.POST(tillReconcileAccess))
	mux.Handle(TillSessionPath, h.getSession, httproute.GET(tillReadAccess))
	mux.HandleUnattended("/", func(w http.ResponseWriter, r *http.Request) {
		api.WriteErrorProblem(w, r, domain.ErrNotFound)
	})
	return mux
}

func (h tillHandler) createTill(w http.ResponseWriter, r *http.Request) {
	serveTillBody(w, r, http.StatusCreated,
		func(ctx context.Context, actor auth.Principal, _ CreateTillRequest) (Till, error) {
			return h.svc.CreateTill(ctx, actor, api.RequestID(ctx))
		})
}

func (h tillHandler) prepareSession(w http.ResponseWriter, r *http.Request) {
	serveTillBody(w, r, http.StatusCreated,
		func(ctx context.Context, actor auth.Principal,
			request PrepareTillSessionRequest,
		) (TillSession, error) {
			return h.svc.PrepareSession(ctx, actor, api.RequestID(ctx),
				r.PathValue(tillPathTillParam), request)
		})
}

func (h tillHandler) openSession(w http.ResponseWriter, r *http.Request) {
	serveTillBody(w, r, http.StatusOK,
		func(ctx context.Context, actor auth.Principal,
			_ TillSessionTransitionRequest,
		) (TillSession, error) {
			return h.svc.OpenSession(ctx, actor, api.RequestID(ctx),
				r.PathValue(tillPathSessionParam))
		})
}

func (h tillHandler) resumeSession(w http.ResponseWriter, r *http.Request) {
	serveTillBody(w, r, http.StatusOK,
		func(ctx context.Context, actor auth.Principal,
			_ TillSessionTransitionRequest,
		) (TillSession, error) {
			return h.svc.ResumeSession(ctx, actor, api.RequestID(ctx),
				r.PathValue(tillPathSessionParam))
		})
}

func (h tillHandler) closeSession(w http.ResponseWriter, r *http.Request) {
	serveTillBody(w, r, http.StatusOK,
		func(ctx context.Context, actor auth.Principal,
			request CloseTillSessionRequest,
		) (TillSession, error) {
			return h.svc.CloseSession(ctx, actor, api.RequestID(ctx),
				r.PathValue(tillPathSessionParam), request)
		})
}

func (h tillHandler) reconcileSession(w http.ResponseWriter, r *http.Request) {
	serveTillBody(w, r, http.StatusOK,
		func(ctx context.Context, actor auth.Principal,
			request ReconcileTillSessionRequest,
		) (TillSession, error) {
			return h.svc.ReconcileSession(ctx, actor, api.RequestID(ctx),
				r.PathValue(tillPathSessionParam), request)
		})
}

func (h tillHandler) suspendSession(w http.ResponseWriter, r *http.Request) {
	serveTillBody(w, r, http.StatusOK,
		func(ctx context.Context, actor auth.Principal,
			request SuspendTillSessionRequest,
		) (TillSession, error) {
			return h.svc.SuspendSession(ctx, actor, api.RequestID(ctx),
				r.PathValue(tillPathSessionParam), request)
		})
}

func (h tillHandler) getSession(w http.ResponseWriter, r *http.Request) {
	if !tillAllowMethod(w, r, http.MethodGet) {
		return
	}
	actor, ok := payoutAccountPrincipal(w, r)
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	session, err := h.svc.GetSession(r.Context(), actor, r.PathValue(tillPathSessionParam))
	if err != nil {
		writePayoutError(w, r, err)
		return
	}
	writePayoutJSON(w, http.StatusOK, session)
}

func serveTillBody[T, R any](w http.ResponseWriter, r *http.Request, status int,
	run func(context.Context, auth.Principal, T) (R, error),
) {
	if !tillAllowMethod(w, r, http.MethodPost) {
		return
	}
	actor, ok := payoutAccountPrincipal(w, r)
	if !ok {
		return
	}
	var request T
	if err := api.DecodeJSON(r, &request); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	body, err := run(r.Context(), actor, request)
	if err != nil {
		writePayoutError(w, r, err)
		return
	}
	writePayoutJSON(w, status, body)
}

func tillAllowMethod(w http.ResponseWriter, r *http.Request, method string) bool {
	if r.Method == method {
		return true
	}
	w.Header().Set("Allow", method)
	api.WriteProblem(w, r, api.Problem{
		Status: http.StatusMethodNotAllowed, Title: http.StatusText(http.StatusMethodNotAllowed),
		Instance: api.RequestID(r.Context()),
	})
	return false
}
