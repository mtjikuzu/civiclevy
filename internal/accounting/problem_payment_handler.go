package accounting

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
)

// Receipt reports and their officer review are separate from journal requests.
const (
	ProblemReportsPath  = "/api/v1/receipts/{receipt}/problem-reports"
	ProblemPaymentsPath = "/api/v1/problem-payments/"
)

func (s *Requests) mountProblems(mux *httproute.Mux) {
	const detail = ProblemPaymentsPath + "{problem}"
	reader := ledgerReader{kind: problemKind, store: s.store, pack: s.pack, writer: audit.NewWriter(s.clock)}
	mux.Handle(detail, s.protect(http.MethodGet, "", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		actor, _ := auth.PrincipalFrom(ctx)
		result, err := reader.read(ctx, ledgerRequest{actor: actor, requestID: api.RequestID(ctx), key: r.PathValue("problem")})
		writeRequestResult(w, r, result, err)
	})), httproute.GET(httproute.Access{
		Roles: s.pack.Permissions[readAccount], Ownership: noRouteScope, Office: staffScope, RequiresPrincipal: true,
		Description: "Accounting staff read problems in the credited account's office.",
	}))
	makers := s.pack.Permissions[makeRequest]
	mux.Handle(ProblemReportsPath, s.problemWrite(false, reader), httproute.POST(httproute.Access{
		Roles: makers, Ownership: makerScope, Office: staffScope, RequiresPrincipal: true,
		Description: "Accounting officers report problems against receipts in scope.",
	}))
	mux.Handle(detail+"/verification", s.problemWrite(true, reader), httproute.POST(httproute.Access{
		Roles: slices.Concat(makers, s.pack.Permissions[approveRequest]), Ownership: "checker", Office: staffScope, RequiresPrincipal: true, SeparationOfDuty: true,
		Description: "A different accounting officer in scope verifies or closes the report.",
	}))
}

func (s *Requests) problemWrite(review bool, reader ledgerReader) http.HandlerFunc {
	replay := func(ctx context.Context, body []byte) ([]byte, error) {
		var saved problemPayment
		if err := json.Unmarshal(body, &saved); err != nil {
			return nil, err
		}
		actor, _ := auth.PrincipalFrom(ctx)
		if err := s.authorizeProblem(actor, review); err != nil {
			return nil, domain.ErrForbidden
		}
		_, err := reader.read(ctx, ledgerRequest{actor: actor, requestID: api.RequestID(ctx), key: saved.Reference})
		if errors.Is(err, domain.ErrNotFound) {
			return nil, domain.ErrForbidden
		}
		return body, err
	}
	write := idempotency.New(s.store).WithReplayRefresh(replay).Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		actor, _ := auth.PrincipalFrom(ctx)
		in := problemChange{actor: actor, correlation: api.RequestID(ctx), receipt: r.PathValue("receipt"), reference: r.PathValue("problem")}
		var body any = &in.report
		if review {
			body = &in.decision
		}
		if err := api.DecodeJSON(r, body); err != nil {
			api.WriteErrorProblem(w, r, err)
			return
		}
		result, err := s.changeProblem(ctx, in)
		writeRequestResult(w, r, result, err)
	}))
	return s.protect(http.MethodPost, "", write)
}
