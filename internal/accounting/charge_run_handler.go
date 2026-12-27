package accounting

import (
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

// ChargeRunsPath is the charges job runs read under the job's own noun.
const (
	ChargeRunsPath = "/api/v1/charge-runs"
	ChargeRunPath  = ChargeRunsPath + "/{run}"
)

type chargeRunHandler struct {
	reader jobReader
}

// NewChargeRunHandler exposes reads of charges job runs.
func NewChargeRunHandler(db *Store, c clock.Clock) http.Handler {
	access := httproute.Access{
		Roles:     creditSweepRoles,
		Ownership: noRouteScope, Office: noRouteScope, RequiresPrincipal: true,
		Description: "Accounting staff may inspect charges job runs.",
	}
	h := chargeRunHandler{reader: jobReader{db: db, clock: c, roles: access.Roles}}
	mux := httproute.NewMux()
	mux.Handle(ChargeRunPath, h.handle, httproute.GET(access))
	mux.HandleUnattended("/", func(w http.ResponseWriter, r *http.Request) {
		api.WriteErrorProblem(w, r, domain.ErrNotFound)
	})
	return mux
}

func (h chargeRunHandler) handle(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	ctx := r.Context()
	principal, ok := auth.PrincipalFrom(ctx)
	if !ok {
		api.WriteErrorProblem(w, r, domain.ErrUnauthorized)
		return
	}
	if h.reader.db == nil || h.reader.clock == nil {
		api.WriteErrorProblem(w, r, domain.ErrUnavailable)
		return
	}
	id, err := strconv.ParseInt(r.PathValue("run"), 10, 64)
	if err != nil || id <= 0 {
		api.WriteErrorProblem(w, r, domain.ErrNotFound)
		return
	}
	runs, err := h.reader.read(ctx, principal, api.RequestID(ctx), jobQuery{id: id, kind: chargesKind})
	if err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(runs[0])
}
