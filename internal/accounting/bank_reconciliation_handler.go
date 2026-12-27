package accounting

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
)

// Bank reconciliation statements use the shared request submission and decision routes.
const (
	BankReconciliationsPath = "/api/v1/bank-reconciliations"
	BankReconciliationPath  = BankReconciliationsPath + "/{reconciliation}"
)

func (s *Requests) mountBankReconciliations(mux *httproute.Mux) error {
	_, err := RegisterRequestKind(s, RequestKind[BankReconciliationRequest]{
		Name: bankReconciliationKind, Permission: reconcileBank,
		Validate: func(_ context.Context, _ pgx.Tx, _ RequestAction, d BankReconciliationRequest) error {
			return d.validate(s.pack)
		},
		Submit: s.submitBankReconciliation, Post: s.approveBankReconciliation,
	})
	if err != nil {
		return err
	}
	open := idempotency.New(s.store).WithReplayRefresh(s.replayMakerRequest(reconcileBank)).Handler(http.HandlerFunc(s.openReconciliationHTTP))
	mux.Handle(BankReconciliationsPath, s.protect(http.MethodPost, "", open), httproute.POST(httproute.Access{
		Roles: s.pack.Permissions[reconcileBank], Ownership: makerScope, Office: staffScope, RequiresPrincipal: true,
		Description: "Treasury officers open bank reconciliations in their assigned office.",
	}))
	reader := ledgerReader{store: s.store, pack: s.pack, writer: audit.NewWriter(s.clock), kind: bankReconciliationKind}
	read := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, _ := auth.PrincipalFrom(r.Context())
		result, err := reader.read(r.Context(), ledgerRequest{actor: actor, requestID: api.RequestID(r.Context()), key: r.PathValue("reconciliation")})
		writeRequestResult(w, r, result, err)
	})
	mux.Handle(BankReconciliationPath, s.protect(http.MethodGet, "", read), httproute.GET(httproute.Access{
		Roles: s.pack.Permissions[readAccount], Ownership: "private_draft", Office: staffScope, RequiresPrincipal: true,
		Description: "Accounting staff see their own drafts and submitted bank reconciliations in their office.",
	}))
	return nil
}

func (s *Requests) openReconciliationHTTP(w http.ResponseWriter, r *http.Request) {
	var dates BankReconciliationRequest
	if err := api.DecodeJSON(r, &dates); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	actor, _ := auth.PrincipalFrom(r.Context())
	result, err := s.openBankReconciliation(r.Context(), actor, api.RequestID(r.Context()), dates)
	writeRequestResult(w, r, result, err)
}

func (s *Requests) replayMakerRequest(permission string) func(context.Context, []byte) ([]byte, error) {
	return func(ctx context.Context, body []byte) ([]byte, error) {
		var saved struct {
			RequestReference string `json:"request_reference"`
		}
		if err := json.Unmarshal(body, &saved); err != nil {
			return nil, err
		}
		actor, _ := auth.PrincipalFrom(ctx)
		if err := s.authorize(actor, permission); err != nil {
			return nil, domain.ErrForbidden
		}
		var allowed bool
		err := s.store.QueryRow(ctx, `SELECT EXISTS(SELECT FROM request WHERE request_reference=$1 AND maker=$2 AND office=$3)`,
			saved.RequestReference, actor.ID, actor.Office).Scan(&allowed)
		if err == nil && !allowed {
			return nil, domain.ErrForbidden
		}
		return body, err
	}
}
