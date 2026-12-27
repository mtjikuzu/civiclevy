package accounting

import (
	"encoding/json"
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

// ImportPath reads the cutover import progress.
const ImportPath = "/api/v1/accounting-import"

// NewImportHandler serves the cutover import progress read.
func NewImportHandler(db *Store, c clock.Clock) http.Handler {
	access := httproute.Access{
		Roles:             accountingJobRoles,
		Ownership:         noRouteScope,
		Office:            noRouteScope,
		RequiresPrincipal: true,
		Description:       "Accounting staff may inspect the handoff import cutover progress.",
	}
	reader := jobReader{db: db, clock: c, roles: access.Roles}
	mux := httproute.NewMux()
	mux.Handle(ImportPath, reader.handleImport, httproute.GET(access))
	return mux
}

func (r jobReader) handleImport(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		api.WriteProblem(w, req, api.Problem{
			Status: http.StatusMethodNotAllowed, Title: http.StatusText(http.StatusMethodNotAllowed),
			Instance: api.RequestID(req.Context()),
		})
		return
	}
	ctx := req.Context()
	principal, ok := auth.PrincipalFrom(ctx)
	if !ok {
		api.WriteErrorProblem(w, req, domain.ErrUnauthorized)
		return
	}
	progress, err := r.readImport(ctx, principal, api.RequestID(ctx))
	if err != nil {
		api.WriteErrorProblem(w, req, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(progress)
}
