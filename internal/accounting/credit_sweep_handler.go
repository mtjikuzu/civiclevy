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

// Credit sweep routes: start a sweep and read its run.
const (
	CreditSweepsPath = "/api/v1/credit-sweeps" //nolint:gosec // route name, not a credential
	CreditSweepPath  = CreditSweepsPath + "/{run}"
)

var creditSweepRoles = []string{
	"accounting_officer", "accounting_supervisor", "chief_accountant", "treasury_officer",
}

type creditSweepHandler struct {
	store *Store
	pack  *countrypack.Pack
	clock clock.Clock
}

// NewCreditSweepHandler exposes credit sweep starts and run reads.
func NewCreditSweepHandler(st *Store, pack *countrypack.Pack, c clock.Clock) http.Handler {
	h := creditSweepHandler{store: st, pack: pack, clock: c}
	access := httproute.Access{
		Roles: creditSweepRoles, Ownership: noRouteScope, Office: noRouteScope,
		RequiresPrincipal: true,
		Description:       "Accounting staff may start credit sweeps and inspect their runs.",
	}
	mux := httproute.NewMux()
	mux.Handle(CreditSweepsPath, h.start, httproute.POST(access))
	mux.Handle(CreditSweepPath, h.read, httproute.GET(access))
	mux.HandleUnattended("/", func(w http.ResponseWriter, r *http.Request) {
		api.WriteErrorProblem(w, r, domain.ErrNotFound)
	})
	return mux
}

func (h creditSweepHandler) start(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, r, http.MethodPost)
		return
	}
	if err := h.authorize(ctx); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	if h.store == nil || h.pack == nil || h.clock == nil {
		api.WriteErrorProblem(w, r, domain.ErrUnavailable)
		return
	}
	var req CreditSweepRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	run, err := StartCreditSweep(ctx, h.store, h.clock, h.pack, req)
	if err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	view, err := loadCreditSweepRun(ctx, h.store, run.ID)
	if err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	background, cancel := context.WithCancel(context.WithoutCancel(ctx))
	go func() {
		defer cancel()
		_, _ = ProcessCreditSweep(background, h.store, h.clock, h.pack, run.ID)
	}()
	w.Header().Set("Location", CreditSweepsPath+"/"+strconv.FormatInt(run.ID, 10))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(view)
}

func (h creditSweepHandler) read(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	if err := h.authorize(ctx); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	if h.store == nil || h.pack == nil || h.clock == nil {
		api.WriteErrorProblem(w, r, domain.ErrUnavailable)
		return
	}
	id, err := strconv.ParseInt(r.PathValue("run"), 10, 64)
	if err != nil || id <= 0 {
		api.WriteErrorProblem(w, r, domain.ErrNotFound)
		return
	}
	principal, _ := auth.PrincipalFrom(ctx)
	view, err := h.readRun(ctx, principal, id)
	if err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(view)
}

func (h creditSweepHandler) authorize(ctx context.Context) error {
	principal, ok := auth.PrincipalFrom(ctx)
	if !ok || principal.ID == "" {
		return domain.ErrUnauthorized
	}
	for _, role := range creditSweepRoles {
		if principal.HasRole(auth.Role(role)) {
			return nil
		}
	}
	return domain.NewForbidden(domain.ReasonRoleMissing, "/roles", "An accounting role is required.")
}

func (h creditSweepHandler) readRun(ctx context.Context, principal auth.Principal,
	id int64) (CreditSweepRun, error) {
	writer := audit.NewWriter(h.clock)
	event := audit.Event{
		Actor: principal.ID, Office: string(principal.Office), Channel: audit.ChannelStaff,
		Purpose: audit.PurposeReadProgress, Correlation: api.RequestID(ctx),
		TargetKind: accountingJobTargetKind, Target: "accounting-job-" + strconv.FormatInt(id, 10),
	}
	var view CreditSweepRun
	err := h.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		view, err = loadCreditSweepRun(ctx, tx, id)
		if err != nil {
			return err
		}
		return writer.RecordRead(ctx, tx, event)
	})
	return view, err
}
