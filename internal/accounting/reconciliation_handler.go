package accounting

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

// ReconciliationRunsPath serves one reconciliation run with its differences.
const ReconciliationRunsPath = "/api/v1/reconciliation-runs/{run}"

// NewReconciliationHandler exposes recorded projection and other reconciliation runs.
func NewReconciliationHandler(db *Store, pack *countrypack.Pack, c clock.Clock) http.Handler {
	mux := httproute.NewMux()
	access := httproute.Access{
		Roles:     []string{"accounting_officer", "accounting_supervisor", "chief_accountant", "treasury_officer"},
		Ownership: noRouteScope, Office: noRouteScope, RequiresPrincipal: true,
		Description: "Accounting staff may inspect reconciliation results across the module.",
	}
	reader := reconciliationReader{db: db, pack: pack, clock: c, roles: access.Roles}
	mux.Handle(ReconciliationRunsPath, reader.handle, httproute.GET(access))
	return mux
}

type reconciliationReader struct {
	db    *Store
	pack  *countrypack.Pack
	clock clock.Clock
	roles []string
}

func (s reconciliationReader) handle(w http.ResponseWriter, r *http.Request) {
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
	id, err := strconv.ParseInt(r.PathValue("run"), 10, 64)
	if err != nil || id <= 0 {
		api.WriteErrorProblem(w, r, domain.ErrNotFound)
		return
	}
	run, err := s.read(ctx, p, api.RequestID(ctx), id)
	if err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(run)
}

func (s reconciliationReader) mayRead(p auth.Principal) bool {
	for _, role := range s.roles {
		if p.HasRole(auth.Role(role)) {
			return true
		}
	}
	return false
}

func (s reconciliationReader) read(ctx context.Context, p auth.Principal, requestID string, id int64) (ReconciliationRun, error) {
	writer := audit.NewWriter(s.clock)
	event := audit.Event{Actor: p.ID, Office: string(p.Office), Channel: audit.ChannelStaff,
		Purpose: audit.PurposeReadProgress, Correlation: requestID,
		TargetKind: "reconciliation_run", Target: "reconciliation-run-" + strconv.FormatInt(id, 10)}
	allowed := s.mayRead(p)
	var run ReconciliationRun
	err := s.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if !allowed {
			event.Reason = string(domain.ReasonRoleMissing)
			return writer.RecordReadDenied(ctx, tx, event)
		}
		var err error
		run, err = readReconciliationRun(ctx, tx, s.pack, id)
		if err != nil {
			return err
		}
		return writer.RecordRead(ctx, tx, event)
	})
	if err != nil {
		return ReconciliationRun{}, err
	}
	if !allowed {
		return ReconciliationRun{}, domain.NewForbidden(domain.ReasonRoleMissing, "/roles", "An accounting role is required.")
	}
	return run, nil
}
