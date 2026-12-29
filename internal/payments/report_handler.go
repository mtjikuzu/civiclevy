package payments

import (
	"context"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

// ReportsPath serves a published Payments report snapshot by kind.
const ReportsPath = "/api/v1/payment-reports/{kind}"

const (
	reportAccessDescription = "Payments staff may read published Payments report snapshots."
	reportTargetKind        = "payment_report"
	reportFormatParam       = "format"
	reportFormatJSON        = "json"
	reportFormatCSV         = "csv"
	reportDayParam          = "day"
	reportDayAliasParam     = "as_of"
	reportJSONContentType   = "application/json"
	reportFormatPointer     = "/format"
	reportFormatReason      = "invalid_format"
	reportDayHeader         = "X-Report-Day"
	reportRunHeader         = "X-Report-Run-Id"
	reportNoStore           = "no-store"
)

var (
	paymentReportRoles     = paymentStaffRoles
	errReportFormatUnknown = errors.New("choose the json or csv format")
)

type reportHandler struct {
	store *Store
	pack  *countrypack.Pack
	clock clock.Clock
}

type reportQuery struct {
	kind string
	day  string
}

// NewReportHandler serves complete Payments report snapshots.
func NewReportHandler(st *Store, pack *countrypack.Pack, c clock.Clock) http.Handler {
	if c == nil {
		c = clock.RealClock{}
	}
	h := reportHandler{store: st, pack: pack, clock: c}
	access := httproute.GET(httproute.Access{
		Roles: paymentReportRoles, Ownership: accessNone, Office: accessNone,
		RequiresPrincipal: true, Description: reportAccessDescription,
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
	if !h.pack.HasPaymentReportKind(kind) {
		api.WriteErrorProblem(w, r, domain.ErrNotFound)
		return
	}
	day, ok := requestReportDay(r)
	if !ok {
		api.WriteErrorProblem(w, r, domain.ErrNotFound)
		return
	}
	format, err := requestReportFormat(r)
	if err != nil {
		writeReportFormatProblem(w, r)
		return
	}
	view, err := h.read(ctx, principal, api.RequestID(ctx), reportQuery{kind: kind, day: day})
	if err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	if format == reportFormatCSV {
		writeReportCSV(w, r, view)
		return
	}
	writeReportJSON(w, view)
}

func requestReportDay(r *http.Request) (string, bool) {
	values := r.URL.Query()
	raw := strings.TrimSpace(values.Get(reportDayParam))
	if raw == "" {
		raw = strings.TrimSpace(values.Get(reportDayAliasParam))
	}
	if raw == "" {
		return "", true
	}
	parsed, err := time.Parse(time.DateOnly, raw)
	if err != nil || parsed.Format(time.DateOnly) != raw {
		return "", false
	}
	return raw, true
}

func requestReportFormat(r *http.Request) (string, error) {
	raw := strings.ToLower(strings.TrimSpace(r.URL.Query().Get(reportFormatParam)))
	switch raw {
	case "":
		if acceptsCSV(r.Header.Get("Accept")) {
			return reportFormatCSV, nil
		}
		return reportFormatJSON, nil
	case reportFormatJSON, reportFormatCSV:
		return raw, nil
	default:
		return "", errReportFormatUnknown
	}
}

func acceptsCSV(header string) bool {
	for _, part := range strings.Split(header, ",") {
		mediaType, params, err := mime.ParseMediaType(strings.TrimSpace(part))
		if err != nil {
			continue
		}
		if mediaType != reportCSVMediaType && mediaType != "application/csv" {
			continue
		}
		if params["q"] == "0" {
			continue
		}
		return true
	}
	return false
}

func writeReportFormatProblem(w http.ResponseWriter, r *http.Request) {
	api.WriteProblem(w, r, api.Problem{
		Status: http.StatusUnprocessableEntity, Instance: api.RequestID(r.Context()),
		Errors: []api.FieldError{{
			Pointer: reportFormatPointer, Reason: reportFormatReason,
			Detail: "Choose the json or csv format.",
		}},
	})
}

func (h reportHandler) read(ctx context.Context, principal auth.Principal,
	requestID string, query reportQuery,
) (ReportView, error) {
	if h.store == nil || h.clock == nil {
		return ReportView{}, domain.ErrUnavailable
	}
	writer := audit.NewWriter(h.clock)
	event := audit.Event{
		Actor: principal.ID, Office: string(principal.Office), Channel: audit.ChannelStaff,
		Purpose: audit.PurposeReadProgress, Correlation: requestID,
		TargetKind: reportTargetKind, Target: reportAuditTarget(query),
	}
	allowed := hasPaymentStaffRole(principal)
	var result ReportView
	var missing error
	err := h.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if !allowed {
			event.Reason = string(domain.ReasonRoleMissing)
			return writer.RecordReadDenied(ctx, tx, event)
		}
		snap, err := loadReportSnapshot(ctx, tx, query.kind, query.day)
		if errors.Is(err, domain.ErrNotFound) {
			missing = domain.ErrNotFound
			event.Reason = string(domain.CodeNotFound)
			return writer.RecordReadDenied(ctx, tx, event)
		}
		if err != nil {
			return err
		}
		view, err := formatReportView(snap)
		if err != nil {
			return err
		}
		result = view
		return writer.RecordRead(ctx, tx, event)
	})
	if err != nil {
		return ReportView{}, err
	}
	if !allowed {
		return ReportView{}, domain.NewForbidden(domain.ReasonRoleMissing, "/roles",
			paymentRoleRequiredDetail)
	}
	if missing != nil {
		return ReportView{}, missing
	}
	return result, nil
}

func reportAuditTarget(query reportQuery) string {
	if query.day == "" {
		return query.kind
	}
	return query.kind + "@" + query.day
}

func setReportHeaders(w http.ResponseWriter, view ReportView) {
	w.Header().Set(reportDayHeader, view.Day)
	w.Header().Set(reportRunHeader, strconv.FormatInt(view.RunID, 10))
	w.Header().Set("Cache-Control", reportNoStore)
}

func writeReportJSON(w http.ResponseWriter, view ReportView) {
	setReportHeaders(w, view)
	w.Header().Set("Content-Type", reportJSONContentType)
	_ = json.NewEncoder(w).Encode(view)
}

func writeReportCSV(w http.ResponseWriter, r *http.Request, view ReportView) {
	data, err := encodeReportCSV(view)
	if err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	setReportHeaders(w, view)
	w.Header().Set("Content-Type", reportCSVCharset)
	w.Header().Set("Content-Disposition",
		reportFilenamePrefix+view.Kind+"-"+view.Day+`.csv"`)
	_, _ = w.Write(data)
}
