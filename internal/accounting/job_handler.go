package accounting

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

// JobsPath is the collection of Accounting job runs.
const JobsPath = "/api/v1/accounting-jobs"

var accountingJobRoles = []string{
	"accounting_officer", "accounting_supervisor", "chief_accountant", "treasury_officer",
}

// NewJobHandler exposes operational metadata for all Accounting job kinds.
func NewJobHandler(db *Store, c clock.Clock) http.Handler {
	mux := httproute.NewMux()
	access := httproute.Access{
		Roles:     accountingJobRoles,
		Ownership: noRouteScope, Office: noRouteScope, RequiresPrincipal: true,
		Description: "Accounting staff may inspect job progress across the module.",
	}
	reader := jobReader{db: db, clock: c, roles: access.Roles}
	mux.Handle(JobsPath, reader.handle, httproute.GET(access))
	mux.Handle(JobsPath+"/{run}", reader.handle, httproute.GET(access))
	mux.HandleUnattended("/", func(w http.ResponseWriter, r *http.Request) {
		api.WriteErrorProblem(w, r, domain.ErrNotFound)
	})
	return mux
}

func (s jobReader) handle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed, Title: http.StatusText(http.StatusMethodNotAllowed)})
		return
	}
	ctx := r.Context()
	p, ok := auth.PrincipalFrom(ctx)
	if !ok {
		api.WriteErrorProblem(w, r, domain.ErrUnauthorized)
		return
	}
	q, err := parseJobQuery(r)
	if errors.Is(err, domain.ErrInvalid) {
		api.WriteProblem(w, r, api.Problem{Status: http.StatusUnprocessableEntity, Instance: api.RequestID(ctx),
			Errors: []api.FieldError{{Pointer: "/before", Reason: "invalid", Detail: "Supply a positive run ID."}}})
		return
	}
	if err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	runs, err := s.read(ctx, p, api.RequestID(ctx), q)
	if err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	var body any = runs
	if q.id != 0 {
		body = runs[0]
	}
	_ = json.NewEncoder(w).Encode(body)
}

func parseJobQuery(r *http.Request) (jobQuery, error) {
	if raw := r.PathValue("run"); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 {
			return jobQuery{}, domain.ErrNotFound
		}
		return jobQuery{id: id}, nil
	}
	values := r.URL.Query()
	q := jobQuery{kind: values.Get("kind")}
	if raw := values.Get("before"); raw != "" {
		before, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || before <= 0 {
			return jobQuery{}, domain.ErrInvalid
		}
		q.before = before
	}
	return q, nil
}
