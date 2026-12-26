package filing

import (
	"fmt"
	"net/http"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

// FilingPerformanceReportPath serves the latest complete filing performance
// snapshot for one reporting period.
const FilingPerformanceReportPath = "/api/v1/reports/filing-performance"

const performanceReportPeriodPointer = "/period"

var filingPerformanceReportAccess = httproute.Access{
	Roles:             []string{string(auth.RoleAuditor), string(auth.RoleSupervisor)},
	Ownership:         accessNoneValue,
	Office:            accessNoneValue,
	RequiresPrincipal: true,
	Description:       "Auditors and supervisors may read the filing performance report; other callers receive 403 role_missing.",
}

// PerformanceReport is one complete snapshot served for a reporting
// period with its cutoff, build time and provisional marker.
type PerformanceReport struct {
	Period      string                  `json:"period"`
	Cutoff      time.Time               `json:"cutoff"`
	BuiltAt     time.Time               `json:"built_at"`
	Provisional bool                    `json:"provisional"`
	Rows        []PerformanceReportRow  `json:"rows"`
	ChannelRows []PerformanceChannelRow `json:"channel_rows"`
}

// PerformanceReportRow is one exact numerator and denominator for a
// period, tax type, segment and measure, carrying the snapshot cutoff.
type PerformanceReportRow struct {
	Period      string    `json:"period"`
	TaxType     string    `json:"tax_type"`
	Segment     string    `json:"segment"`
	Measure     string    `json:"measure"`
	Numerator   int64     `json:"numerator"`
	Denominator int64     `json:"denominator"`
	Cutoff      time.Time `json:"cutoff"`
}

type performanceReportHandler struct {
	store PerformanceQueryer
	pack  *countrypack.Pack
	clock clock.Clock
}

// NewPerformanceReportHandler serves the latest complete filing performance
// snapshot over the Filing schema store. Reads never build or recompute a
// snapshot.
func NewPerformanceReportHandler(st PerformanceQueryer, pack *countrypack.Pack,
	c clock.Clock,
) http.Handler {
	if c == nil {
		c = clock.RealClock{}
	}
	h := performanceReportHandler{store: st, pack: pack, clock: c}
	mux := httproute.NewMux()
	mux.Handle(FilingPerformanceReportPath, h.handleRead, httproute.GET(filingPerformanceReportAccess))
	mux.HandleUnattended("/", h.handleNotFound)
	return mux
}

func (h performanceReportHandler) handleRead(w http.ResponseWriter, r *http.Request) {
	if !requireGet(w, r) {
		return
	}
	actor, ok := obligationPrincipal(w, r)
	if !ok {
		return
	}
	if !actor.HasAnyRole(auth.RoleAuditor, auth.RoleSupervisor) {
		api.WriteErrorProblem(w, r, domain.NewForbidden(domain.ReasonRoleMissing, "/roles",
			"caller lacks an auditor or supervisor role"))
		return
	}
	period, ok := h.reportPeriod(w, r)
	if !ok {
		return
	}
	snapshot, found, err := LoadLatestCompletePerformanceSnapshot(r.Context(), h.store, period)
	if err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	if !found {
		api.WriteErrorProblem(w, r, domain.NewConflict(domain.ReasonReportNotReady,
			performanceReportPeriodPointer,
			"no complete filing performance snapshot for this period"))
		return
	}
	report, err := h.buildReport(snapshot, period, r)
	if err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, report)
}

func (h performanceReportHandler) reportPeriod(w http.ResponseWriter, r *http.Request) (string, bool) {
	period := r.URL.Query().Get("period")
	if period == "" {
		day, err := h.localDay()
		if err != nil {
			api.WriteErrorProblem(w, r, err)
			return "", false
		}
		period, err = PerformancePeriod(day)
		if err != nil {
			api.WriteErrorProblem(w, r, err)
			return "", false
		}
	}
	if _, _, err := PerformancePeriodBounds(period); err != nil {
		writePerformanceReportValidation(w, r, performanceReportPeriodPointer,
			"invalid_format", "must be a reporting period in YYYY-Qn form")
		return "", false
	}
	return period, true
}

func (h performanceReportHandler) localDay() (string, error) {
	now := h.clock.Now()
	if h.pack != nil {
		return h.pack.LocalDay(now)
	}
	return now.Format(time.DateOnly), nil
}

func (h performanceReportHandler) buildReport(snapshot PerformanceSnapshot,
	period string, r *http.Request,
) (PerformanceReport, error) {
	cutoffDay := snapshot.Cutoff.Format(time.DateOnly)
	if h.pack != nil {
		day, err := h.pack.LocalDay(snapshot.Cutoff)
		if err != nil {
			return PerformanceReport{}, fmt.Errorf("report cutoff day: %w", err)
		}
		cutoffDay = day
	}
	_, periodEnd, err := PerformancePeriodBounds(period)
	if err != nil {
		return PerformanceReport{}, err
	}
	query := r.URL.Query()
	taxType := query.Get("tax_type")
	segment := query.Get("segment")
	matches := func(tax, group string) bool {
		return (taxType == "" || taxType == tax) && (segment == "" || segment == group)
	}
	channels := make([]PerformanceChannelRow, 0, len(snapshot.ChannelRows))
	for _, row := range snapshot.ChannelRows {
		if matches(row.TaxType, row.Segment) {
			channels = append(channels, row)
		}
	}
	rows := make([]PerformanceReportRow, 0, len(snapshot.Rows))
	for _, row := range snapshot.Rows {
		if !matches(row.TaxType, row.Segment) {
			continue
		}
		rows = append(rows, PerformanceReportRow{
			Period: row.Period, TaxType: row.TaxType, Segment: row.Segment,
			Measure: row.Measure, Numerator: row.Numerator,
			Denominator: row.Denominator, Cutoff: snapshot.Cutoff,
		})
	}
	return PerformanceReport{
		Period:      snapshot.Period,
		Cutoff:      snapshot.Cutoff,
		BuiltAt:     snapshot.BuiltAt,
		Provisional: cutoffDay < periodEnd,
		Rows:        rows,
		ChannelRows: channels,
	}, nil
}

func writePerformanceReportValidation(w http.ResponseWriter, r *http.Request,
	pointer, reason, detail string,
) {
	api.WriteProblem(w, r, api.Problem{
		Type:     api.TypeBlank,
		Title:    http.StatusText(http.StatusUnprocessableEntity),
		Status:   http.StatusUnprocessableEntity,
		Detail:   validationFailedDetail,
		Instance: api.RequestID(r.Context()),
		Errors: []api.FieldError{{
			Pointer: pointer, Reason: reason, Detail: detail,
		}},
	})
}

func (h performanceReportHandler) handleNotFound(w http.ResponseWriter, r *http.Request) {
	api.WriteProblem(w, r, api.Problem{
		Type:     api.TypeBlank,
		Title:    http.StatusText(http.StatusNotFound),
		Status:   http.StatusNotFound,
		Detail:   api.SafeDetail(http.StatusNotFound),
		Instance: api.RequestID(r.Context()),
	})
}
