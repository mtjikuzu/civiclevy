package accounting

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

// ReportsPath serves a published Accounting report snapshot by kind.
const ReportsPath = "/api/v1/accounting-reports/{kind}"

type reportHandler struct {
	store *Store
	pack  *countrypack.Pack
	clock clock.Clock
	roles []string
}

// NewReportHandler serves the latest complete Accounting report snapshot.
// Reads never build or recompute a snapshot.
func NewReportHandler(st *Store, pack *countrypack.Pack, c clock.Clock) http.Handler {
	if c == nil {
		c = clock.RealClock{}
	}
	h := reportHandler{store: st, pack: pack, clock: c, roles: pack.Permissions[readAccount]}
	access := httproute.GET(httproute.Access{
		Roles: h.roles, Ownership: noRouteScope, Office: noRouteScope, RequiresPrincipal: true,
		Description: "Accounting staff may read published Accounting report snapshots.",
	})
	mux := httproute.NewMux()
	mux.Handle(ReportsPath, h.serve, access)
	return mux
}

func (h reportHandler) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		api.WriteProblem(w, r, api.Problem{
			Status: http.StatusMethodNotAllowed, Instance: api.RequestID(r.Context()),
		})
		return
	}
	ctx := r.Context()
	principal, ok := auth.PrincipalFrom(ctx)
	if !ok {
		api.WriteErrorProblem(w, r, domain.ErrUnauthorized)
		return
	}
	kind := r.PathValue("kind")
	if !knownReportKind(kind) {
		writeReportKindUnknown(w, r)
		return
	}
	report, err := h.read(ctx, principal, api.RequestID(ctx), kind)
	if err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(report)
}

func writeReportKindUnknown(w http.ResponseWriter, r *http.Request) {
	api.WriteProblem(w, r, api.Problem{
		Status: http.StatusUnprocessableEntity, Instance: api.RequestID(r.Context()),
		Errors: []api.FieldError{{
			Pointer: "/kind", Reason: "report_kind_unknown", Detail: "Choose the arrears or refund report kind.",
		}},
	})
}

func knownReportKind(kind string) bool {
	return kind == reportKindArrears || kind == refundKind
}

func (h reportHandler) read(ctx context.Context, principal auth.Principal,
	requestID, kind string,
) (ReportView, error) {
	if h.store == nil {
		return ReportView{}, errors.New("accounting report store unavailable")
	}
	writer := audit.NewWriter(h.clock)
	event := audit.Event{
		Actor: principal.ID, Office: string(principal.Office), Channel: audit.ChannelStaff,
		Purpose: audit.PurposeReadProgress, Correlation: requestID,
		TargetKind: "accounting_report", Target: kind,
	}
	allowed := hasAccountRole(principal, h.roles)
	var result ReportView
	var denied error
	err := h.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if !allowed {
			event.Reason = string(domain.ReasonRoleMissing)
			return writer.RecordReadDenied(ctx, tx, event)
		}
		snap, err := loadLatestCompleteReport(ctx, tx, kind)
		if errors.Is(err, domain.ErrNotFound) {
			denied = domain.NewConflict(domain.ReasonReportNotReady, "/kind",
				"No complete report snapshot is available.")
			event.Reason = string(domain.ReasonReportNotReady)
			return writer.RecordReadDenied(ctx, tx, event)
		}
		if err != nil {
			return err
		}
		report, err := formatReportView(h.pack, snap)
		if err != nil {
			return err
		}
		result = report
		return writer.RecordRead(ctx, tx, event)
	})
	if err != nil {
		return ReportView{}, err
	}
	if !allowed {
		return ReportView{}, domain.NewForbidden(domain.ReasonRoleMissing, "/roles",
			"An accounting read role is required.")
	}
	if denied != nil {
		return ReportView{}, denied
	}
	return result, nil
}
