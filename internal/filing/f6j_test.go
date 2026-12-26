package filing_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func f6jAuditor() auth.Principal {
	return auth.Principal{
		ID: "principal-auditor-a", Roles: []auth.Role{auth.RoleAuditor},
		Office: "A", Offices: []auth.Office{"A"},
	}
}

func f6jSupervisor() auth.Principal {
	return auth.Principal{
		ID: "principal-supervisor-b", Roles: []auth.Role{auth.RoleSupervisor},
		Office: "B", Offices: []auth.Office{"B"},
	}
}

func f6jRequest(t *testing.T, handler http.Handler, method, target string,
	actor auth.Principal,
) *httptest.ResponseRecorder {
	t.Helper()
	ctx := api.WithRequestID(t.Context(), "req-f6j")
	if actor.ID != "" {
		ctx = auth.WithPrincipal(ctx, actor)
	}
	req := httptest.NewRequestWithContext(ctx, method, target, http.NoBody)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func f6jBuildSnapshot(t *testing.T, st *store.Store, pack *countrypack.Pack, at time.Time) {
	t.Helper()
	if err := filing.NewDaily(st, pack, newDailyTestClock(at)).RunPerformanceSnapshot(t.Context()); err != nil {
		t.Fatalf("RunPerformanceSnapshot at %s: %v", at.Format(time.RFC3339), err)
	}
}

func f6jDecodeReport(t *testing.T, rec *httptest.ResponseRecorder) filing.PerformanceReport {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("report status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var report filing.PerformanceReport
	if err := json.Unmarshal(rec.Body.Bytes(), &report); err != nil {
		t.Fatalf("decode report: %v", err)
	}
	return report
}

func f6jAssertProblem(t *testing.T, rec *httptest.ResponseRecorder, wantStatus int,
	pointer, reason string, wantIssue bool,
) {
	t.Helper()
	if rec.Code != wantStatus {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, wantStatus, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != api.ProblemMediaType {
		t.Fatalf("content-type = %q, want %s", got, api.ProblemMediaType)
	}
	var problem api.Problem
	if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil {
		t.Fatalf("decode problem: %v", err)
	}
	if problem.Status != wantStatus || problem.Instance == "" || problem.Title == "" {
		t.Fatalf("problem = %+v, want status %d with instance and title", problem, wantStatus)
	}
	if !wantIssue {
		return
	}
	if len(problem.Errors) != 1 {
		t.Fatalf("problem errors = %+v, want one issue", problem.Errors)
	}
	issue := problem.Errors[0]
	if issue.Pointer != pointer || issue.Reason != reason || issue.Detail == "" {
		t.Fatalf("problem issue = %+v, want %s %s with detail", issue, pointer, reason)
	}
}

func f6jSnapshotState(t *testing.T, st *store.Store) string {
	t.Helper()
	var snapshots, rows, channels int64
	if err := st.QueryRow(t.Context(),
		`SELECT (SELECT count(*) FROM performance_snapshot),
		        (SELECT count(*) FROM performance_snapshot_row),
		        (SELECT count(*) FROM performance_snapshot_channel)`).
		Scan(&snapshots, &rows, &channels); err != nil {
		t.Fatalf("count performance snapshots: %v", err)
	}
	return fmt.Sprintf("%d:%d:%d", snapshots, rows, channels)
}

func TestF6jServesLatestCompleteSnapshotRowsAndCutoff(t *testing.T) {
	t.Parallel()
	st, _ := f6iOpenStore(t)
	pack := f1dReferencePack(t)
	f6iSeedMeasureMix(t, st)
	at := time.Date(2027, time.April, 15, 2, 0, 0, 0, time.UTC)
	f6jBuildSnapshot(t, st, pack, at)
	handler := filing.NewPerformanceReportHandler(st, pack, newDailyTestClock(at))
	before := f6jSnapshotState(t, st)

	rec := f6jRequest(t, handler, http.MethodGet,
		filing.FilingPerformanceReportPath+"?period="+f6iPeriod, f6jAuditor())
	report := f6jDecodeReport(t, rec)
	if report.Period != f6iPeriod || !report.Cutoff.Equal(at) || !report.BuiltAt.Equal(at) ||
		report.Provisional || len(report.Rows) != 30 {
		t.Fatalf("report = %+v, want complete %s at %s with 30 rows", report, f6iPeriod, at)
	}
	rows := make(map[string]filing.PerformanceReportRow, len(report.Rows))
	for _, row := range report.Rows {
		if row.Period != f6iPeriod || !row.Cutoff.Equal(at) {
			t.Fatalf("row = %+v, want period %s cutoff %s", row, f6iPeriod, at)
		}
		rows[row.TaxType+"|"+row.Segment+"|"+row.Measure] = row
	}
	onTime := rows["vat|large|"+filing.PerformanceMeasureFiledOnTime]
	if onTime.Numerator != 3 || onTime.Denominator != 8 {
		t.Fatalf("vat large on-time = %+v, want 3/8", onTime)
	}
	electronic := rows["vat|large|"+filing.PerformanceMeasureFiledElectronically]
	if electronic.Numerator != 4 || electronic.Denominator != 8 {
		t.Fatalf("vat large electronic = %+v, want 4/8", electronic)
	}
	f6jAssertFilter(t, handler, "?period="+f6iPeriod+"&tax_type=vat", 20, 1, "vat", "")
	f6jAssertFilter(t, handler, "?period="+f6iPeriod+"&segment=small", 10, 0, "", "small")
	f6jAssertFilter(t, handler, "?period="+f6iPeriod+"&tax_type=vat&segment=small", 10, 0, "vat", "small")
	f6jAssertFilter(t, handler, "?period="+f6iPeriod+"&tax_type=none", 0, 0, "", "")
	if after := f6jSnapshotState(t, st); after != before {
		t.Fatalf("report reads changed snapshot state: before=%s after=%s", before, after)
	}
}

func f6jAssertFilter(t *testing.T, handler http.Handler, query string, want, wantChannels int,
	taxType, segment string,
) {
	t.Helper()
	report := f6jDecodeReport(t, f6jRequest(t, handler, http.MethodGet,
		filing.FilingPerformanceReportPath+query, f6jAuditor()))
	if len(report.ChannelRows) != wantChannels {
		t.Fatalf("filter %s returned %d channel groups, want %d", query, len(report.ChannelRows), wantChannels)
	}
	if len(report.Rows) != want {
		t.Fatalf("filter %s rows = %d, want %d", query, len(report.Rows), want)
	}
	for _, row := range report.Rows {
		if taxType != "" && row.TaxType != taxType {
			t.Fatalf("filter %s returned tax_type %q", query, row.TaxType)
		}
		if segment != "" && row.Segment != segment {
			t.Fatalf("filter %s returned segment %q", query, row.Segment)
		}
	}
}

func TestF6jRefusesWithoutCompleteSnapshotAndLeavesStateUnchanged(t *testing.T) {
	t.Parallel()
	st, _ := f6iOpenStore(t)
	pack := f1dReferencePack(t)
	at := time.Date(2027, time.April, 15, 2, 0, 0, 0, time.UTC)
	handler := filing.NewPerformanceReportHandler(st, pack, newDailyTestClock(at))
	if _, err := st.Exec(t.Context(),
		`INSERT INTO performance_snapshot (period, cutoff, built_at, complete)
		 VALUES ($1, $2, $2, false)`, f6iPeriod, at); err != nil {
		t.Fatalf("insert incomplete snapshot: %v", err)
	}
	before := f6jSnapshotState(t, st)
	for _, query := range []string{"?period=" + f6iPeriod, "?period=2027-Q3"} {
		rec := f6jRequest(t, handler, http.MethodGet,
			filing.FilingPerformanceReportPath+query, f6jAuditor())
		f6jAssertProblem(t, rec, http.StatusConflict, "/period",
			string(domain.ReasonReportNotReady), true)
		if f6jSnapshotState(t, st) != before {
			t.Fatalf("refused report %s changed snapshot state", query)
		}
	}
}

func TestF6jOnlyAuditorsAndSupervisorsReadReport(t *testing.T) {
	t.Parallel()
	st, _ := f6iOpenStore(t)
	pack := f1dReferencePack(t)
	at := time.Date(2027, time.April, 1, 2, 0, 0, 0, time.UTC)
	f6iSeedFirstSimplePeriod(t, st)
	f6jBuildSnapshot(t, st, pack, at)
	handler := filing.NewPerformanceReportHandler(st, pack, newDailyTestClock(at))
	target := filing.FilingPerformanceReportPath + "?period=" + f6iPeriod
	before := f6jSnapshotState(t, st)

	for _, actor := range []auth.Principal{
		f1eOwner1(),
		{ID: "principal-maker-a", Roles: []auth.Role{auth.RoleMaker}, Office: "A", Offices: []auth.Office{"A"}},
		f1eCheckerA(),
		{ID: "principal-commissioner-a", Roles: []auth.Role{auth.RoleCommissioner}, Office: "A", Offices: []auth.Office{"A"}},
		{ID: "principal-service", Roles: []auth.Role{auth.RoleService}, Office: "A", Offices: []auth.Office{"A"}},
	} {
		rec := f6jRequest(t, handler, http.MethodGet, target, actor)
		f6jAssertProblem(t, rec, http.StatusForbidden, "/roles",
			string(domain.ReasonRoleMissing), true)
		if f6jSnapshotState(t, st) != before {
			t.Fatalf("refused role %v changed snapshot state", actor.Roles)
		}
	}
	if len(f6jDecodeReport(t, f6jRequest(t, handler, http.MethodGet, target, f6jAuditor())).Rows) != 10 {
		t.Fatal("auditor did not read ten rows")
	}
	if len(f6jDecodeReport(t, f6jRequest(t, handler, http.MethodGet, target, f6jSupervisor())).Rows) != 10 {
		t.Fatal("supervisor did not read ten rows")
	}
}

func TestF6jMarksOpenQuarterProvisionalAndDefaultsPeriod(t *testing.T) {
	t.Parallel()
	st, _ := f6iOpenStore(t)
	pack := f1dReferencePack(t)
	f6iSeedFirstSimplePeriod(t, st)
	openAt := time.Date(2027, time.February, 15, 2, 0, 0, 0, time.UTC)
	f6jBuildSnapshot(t, st, pack, openAt)
	handler := filing.NewPerformanceReportHandler(st, pack, newDailyTestClock(openAt))
	provisional := f6jDecodeReport(t, f6jRequest(t, handler, http.MethodGet,
		filing.FilingPerformanceReportPath, f6jAuditor()))
	if provisional.Period != f6iPeriod || !provisional.Provisional ||
		!provisional.Cutoff.Equal(openAt) || len(provisional.Rows) != 10 {
		t.Fatalf("open quarter report = %+v, want provisional %s at %s", provisional, f6iPeriod, openAt)
	}
	closedAt := time.Date(2027, time.April, 1, 2, 0, 0, 0, time.UTC)
	f6jBuildSnapshot(t, st, pack, closedAt)
	closed := f6jDecodeReport(t, f6jRequest(t, handler, http.MethodGet,
		filing.FilingPerformanceReportPath+"?period="+f6iPeriod, f6jAuditor()))
	if closed.Provisional || !closed.Cutoff.Equal(closedAt) || !closed.BuiltAt.Equal(closedAt) {
		t.Fatalf("closed quarter report = %+v, want latest complete cutoff %s", closed, closedAt)
	}
	nilPack := filing.NewPerformanceReportHandler(st, nil, newDailyTestClock(closedAt))
	fallback := f6jDecodeReport(t, f6jRequest(t, nilPack, http.MethodGet,
		filing.FilingPerformanceReportPath+"?period="+f6iPeriod, f6jAuditor()))
	if fallback.Provisional || !fallback.Cutoff.Equal(closedAt) {
		t.Fatalf("nil pack report = %+v, want closed at %s", fallback, closedAt)
	}
	f6jAssertProblem(t, f6jRequest(t, nilPack, http.MethodGet,
		filing.FilingPerformanceReportPath, f6jAuditor()),
		http.StatusConflict, "/period", string(domain.ReasonReportNotReady), true)
}

func TestF6jValidationErrorsAndMethodRefusals(t *testing.T) {
	t.Parallel()
	st, _ := f6iOpenStore(t)
	pack := f1dReferencePack(t)
	at := time.Date(2027, time.April, 15, 2, 0, 0, 0, time.UTC)
	handler := filing.NewPerformanceReportHandler(st, pack, newDailyTestClock(at))
	before := f6jSnapshotState(t, st)
	for _, period := range []string{"2027-Q5", "2027Q1", "abcd-Q1"} {
		rec := f6jRequest(t, handler, http.MethodGet,
			filing.FilingPerformanceReportPath+"?period="+period, f6jAuditor())
		f6jAssertProblem(t, rec, http.StatusUnprocessableEntity, "/period", "invalid_format", true)
		if f6jSnapshotState(t, st) != before {
			t.Fatalf("invalid period %s changed snapshot state", period)
		}
	}
	f6jAssertProblem(t, f6jRequest(t, handler, http.MethodPost,
		filing.FilingPerformanceReportPath+"?period="+f6iPeriod, f6jAuditor()),
		http.StatusMethodNotAllowed, "", "", false)
	if got := f6jRequest(t, handler, http.MethodPost,
		filing.FilingPerformanceReportPath, f6jAuditor()).Header().Get("Allow"); got != http.MethodGet {
		t.Fatalf("405 Allow = %q, want GET", got)
	}
	f6jAssertProblem(t, f6jRequest(t, handler, http.MethodGet,
		filing.FilingPerformanceReportPath+"?period="+f6iPeriod, auth.Principal{}),
		http.StatusUnauthorized, "", "", false)
	f6jAssertProblem(t, f6jRequest(t, handler, http.MethodGet, "/api/v1/unknown",
		f6jAuditor()), http.StatusNotFound, "", "", false)
	f6jAssertProblem(t, f6jRequest(t,
		filing.NewPerformanceReportHandler(nil, pack, newDailyTestClock(at)),
		http.MethodGet, filing.FilingPerformanceReportPath+"?period="+f6iPeriod, f6jAuditor()),
		http.StatusInternalServerError, "", "", false)
	badPack := *pack
	badPack.Timezone = "Not/AZone"
	f6jAssertProblem(t, f6jRequest(t,
		filing.NewPerformanceReportHandler(st, &badPack, newDailyTestClock(at)),
		http.MethodGet, filing.FilingPerformanceReportPath, f6jAuditor()),
		http.StatusInternalServerError, "", "", false)
}
