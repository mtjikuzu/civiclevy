package accounting

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
)

// Revenue budget routes use the accounting request reference.
const (
	RevenueBudgetsPath = "/api/v1/revenue-budgets"
	RevenueBudgetPath  = RevenueBudgetsPath + "/{budget}"
)

// NewRequestHandler registers the configured request kinds and their routes
// on the same service that submits and decides the work.
func NewRequestHandler(st *Store, pack *countrypack.Pack, c clock.Clock) (http.Handler, error) {
	s := NewRequests(st, pack, c)
	drafts, err := RegisterRequestKind(s, RequestKind[budgetDraft]{
		Name: budgetKind, Permission: makeRequest, Validate: s.validateBudget, Post: s.approveBudget,
	})
	if err != nil {
		return nil, err
	}
	mux := s.Handler()
	save := idempotency.New(st).WithReplayRefresh(s.replayBudget).Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body budgetInput
		if err := api.DecodeJSON(r, &body); err != nil {
			api.WriteErrorProblem(w, r, err)
			return
		}
		ctx := r.Context()
		actor, _ := auth.PrincipalFrom(ctx)
		result, err := saveBudgetDraft(ctx, drafts, actor, api.RequestID(ctx), body)
		result.Payload = nil
		writeRequestResult(w, r, result, err)
	}))
	mux.Handle(RevenueBudgetsPath, s.protect(http.MethodPost, "", save), httproute.POST(httproute.Access{
		Roles: pack.Permissions[makeRequest], Ownership: "maker", Office: staffScope, RequiresPrincipal: true,
		Description: "Accounting makers create or correct their own budget drafts in scope.",
	}))
	reader := ledgerReader{store: st, pack: pack, writer: audit.NewWriter(c), kind: budgetKind}
	mux.Handle(RevenueBudgetPath, s.protect(http.MethodGet, "", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		actor, _ := auth.PrincipalFrom(ctx)
		result, err := reader.read(ctx, ledgerRequest{actor: actor, requestID: api.RequestID(ctx), key: r.PathValue("budget")})
		writeRequestResult(w, r, result, err)
	})), httproute.GET(httproute.Access{
		Roles: pack.Permissions[readAccount], Ownership: noRouteScope, Office: staffScope, RequiresPrincipal: true,
		Description: "Accounting staff read approved budget versions in their office.",
	}))
	return mux, nil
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
