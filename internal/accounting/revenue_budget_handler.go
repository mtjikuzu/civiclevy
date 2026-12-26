package accounting

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
)

// Revenue budget routes for officers.
const (
	BudgetExecutionPath = "/api/v1/budget-execution"
	RevenueBudgetsPath  = "/api/v1/revenue-budgets"
	RevenueBudgetPath   = RevenueBudgetsPath + "/{budget}"
)

func (s *Requests) mountBudgets(mux *httproute.Mux) error {
	drafts, err := RegisterRequestKind(s, RequestKind[budgetDraft]{
		Name: budgetKind, Permission: makeRequest, Validate: s.validateBudget, Post: s.approveBudget,
	})
	if err != nil {
		return err
	}
	save := idempotency.New(s.store).WithReplayRefresh(s.replayBudget).Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body budgetInput
		if err := api.DecodeJSON(r, &body); err != nil {
			api.WriteErrorProblem(w, r, err)
			return
		}
		if (body.Reference == "" && body.Revision != 0) || (body.Reference != "" && body.Revision < 1) {
			invalidRequestNumber(w, r, "/revision")
			return
		}
		ctx := r.Context()
		actor, _ := auth.PrincipalFrom(ctx)
		result, err := saveBudgetDraft(ctx, drafts, actor, api.RequestID(ctx), body)
		result.Payload = nil
		writeRequestResult(w, r, result, err)
	}))
	mux.Handle(RevenueBudgetsPath, s.protect(http.MethodPost, "", save), httproute.POST(httproute.Access{
		Roles: s.pack.Permissions[makeRequest], Ownership: makerScope, Office: staffScope, RequiresPrincipal: true,
		Description: "Accounting makers create or correct their own budget drafts in scope.",
	}))
	reader := ledgerReader{store: s.store, pack: s.pack, writer: audit.NewWriter(s.clock), kind: budgetKind}
	access := httproute.GET(httproute.Access{
		Roles: s.pack.Permissions[readAccount], Ownership: noRouteScope, Office: staffScope, RequiresPrincipal: true,
		Description: "Accounting staff read approved budget versions in their office.",
	})
	mux.Handle(RevenueBudgetPath, s.protect(http.MethodGet, "", http.HandlerFunc(reader.budgetHTTP)), access)
	reader.kind = executionKind
	mux.Handle(BudgetExecutionPath, s.protect(http.MethodGet, "", http.HandlerFunc(reader.budgetHTTP)), access)
	return nil
}

func (s ledgerReader) budgetHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	actor, _ := auth.PrincipalFrom(ctx)
	req := ledgerRequest{actor: actor, requestID: api.RequestID(ctx), key: r.PathValue("budget")}
	if s.kind == executionKind {
		params := r.URL.Query()
		req.key, req.period = params.Get("fiscal_year"), params.Get("through_month")
	}
	result, err := s.read(ctx, req)
	writeRequestResult(w, r, result, err)
}

func (s *Requests) replayBudget(ctx context.Context, body []byte) ([]byte, error) {
	var saved Request
	if err := json.Unmarshal(body, &saved); err != nil {
		return nil, err
	}
	actor, _ := auth.PrincipalFrom(ctx)
	err := s.checkReplayAccess(ctx, requestChange{actor: actor, correlation: api.RequestID(ctx), kind: budgetKind, reference: saved.Reference, next: draftState})
	if errors.Is(err, domain.ErrNotFound) {
		return nil, domain.ErrForbidden
	}
	return body, err
}
