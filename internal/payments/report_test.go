package payments_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const (
	reportDayOne = "2026-01-31"
	reportDayTwo = "2026-02-01"
	reportLate   = "RC-LATE"
)

type reportFixture struct {
	store *payments.Store
	pack  *countrypack.Pack
	clock clock.Clock
}

type reportRow struct {
	runID   int64
	builtAt time.Time
	rows    string
}

func newReportFixture(t *testing.T, at time.Time) reportFixture {
	t.Helper()
	ctx := t.Context()
	st, err := payments.OpenStore(ctx, storetest.MigratedURL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.ApplyRuntimeGrants(ctx); err != nil {
		t.Fatal(err)
	}
	c := clock.NewFixedClock(at)
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	return reportFixture{store: st, pack: pack, clock: c}
}

func (f reportFixture) at(t *testing.T, c clock.Clock) reportFixture {
	t.Helper()
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	return reportFixture{store: f.store, pack: pack, clock: c}
}

func (f reportFixture) build(t *testing.T, day string) {
	t.Helper()
	job := payments.ReportBuild{Store: f.store, Pack: f.pack, Clock: f.clock}
	if err := job.Build(t.Context(), day); err != nil {
		t.Fatal(err)
	}
}

func readReportRow(t *testing.T, f reportFixture, kind, day string) reportRow {
	t.Helper()
	var row reportRow
	err := f.store.QueryRow(t.Context(), `SELECT run_id, built_at, rows::text
		FROM payments.report_snapshot WHERE kind=$1 AND day=$2::date AND state='complete'`,
		kind, day).Scan(&row.runID, &row.builtAt, &row.rows)
	if err != nil {
		t.Fatalf("read snapshot %s/%s: %v", kind, day, err)
	}
	return row
}

func reportCount(t *testing.T, f reportFixture, query string, args ...any) int {
	t.Helper()
	var count int
	if err := f.store.QueryRow(t.Context(), query, args...).Scan(&count); err != nil {
		t.Fatalf("count query: %v", err)
	}
	return count
}

func insertLateClaim(t *testing.T, f reportFixture) {
	t.Helper()
	_, err := f.store.Exec(t.Context(), `INSERT INTO payments.approval
		(target_kind, target_reference, maker, pinned_schedule)
		VALUES ('refund_claim', $1, 'late-maker', '{}'::jsonb)`, reportLate)
	if err != nil {
		t.Fatal(err)
	}
}

func TestReportBuildWritesEachKindOncePerDay(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC)
	f := newReportFixture(t, at)
	job := payments.ReportBuild{Store: f.store, Pack: f.pack, Clock: f.clock}
	if err := job.RunDaily(t.Context(), "daily-run"); err != nil {
		t.Fatal(err)
	}
	kinds := f.pack.PaymentReportKinds()
	first := readReportRow(t, f, kinds[0], reportDayOne)
	assertBuiltSnapshotRow(t, f, first, at)
	if err := job.RunDaily(t.Context(), "daily-run"); err != nil {
		t.Fatal(err)
	}
	again := readReportRow(t, f, kinds[0], reportDayOne)
	if again.runID != first.runID || !again.builtAt.Equal(first.builtAt) || again.rows != first.rows {
		t.Fatalf("second run changed snapshot: %+v, first %+v", again, first)
	}
	snapshots := reportCount(t, f,
		`SELECT count(*) FROM payments.report_snapshot WHERE day=$1::date AND state='complete'`,
		reportDayOne)
	if snapshots != len(kinds) {
		t.Fatalf("snapshots for %s = %d, want %d", reportDayOne, snapshots, len(kinds))
	}
	runs := reportCount(t, f, `SELECT count(*) FROM payments.job_run WHERE kind=$1 AND state='finished'`,
		payments.JobReportBuild)
	if runs != 2 {
		t.Fatalf("finished report_build runs = %d, want 2", runs)
	}
	assertSnapshotImmutable(t, f, kinds[0], reportDayOne)
}

func assertBuiltSnapshotRow(t *testing.T, f reportFixture, row reportRow, at time.Time) {
	t.Helper()
	if row.runID <= 0 || !row.builtAt.Equal(at) || row.rows != "[]" {
		t.Fatalf("built snapshot = %+v, want run, built_at %v and empty rows", row, at)
	}
	var kind, state string
	err := f.store.QueryRow(t.Context(), `SELECT kind, state FROM payments.job_run WHERE id=$1`,
		row.runID).Scan(&kind, &state)
	if err != nil || kind != payments.JobReportBuild || state != "finished" {
		t.Fatalf("snapshot run = %s/%s, %v", kind, state, err)
	}
}

func assertSnapshotImmutable(t *testing.T, f reportFixture, kind, day string) {
	t.Helper()
	_, err := f.store.Exec(t.Context(), `UPDATE payments.report_snapshot
		SET rows='[{"label":"changed"}]'::jsonb WHERE kind=$1 AND day=$2::date`, kind, day)
	if err == nil || !strings.Contains(err.Error(), "immutable") {
		t.Fatalf("complete snapshot update = %v, want immutable refusal", err)
	}
}

func reportGet(t *testing.T, h http.Handler, method, target string, role auth.Role, status int) *httptest.ResponseRecorder {
	t.Helper()
	ctx := api.WithRequestID(t.Context(), "example-request")
	if role != "" {
		ctx = auth.WithPrincipal(ctx, auth.Principal{
			ID: "reader", Roles: []auth.Role{role}, Office: "A",
		})
	}
	req := httptest.NewRequestWithContext(ctx, method, target, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != status || (status >= 400 && rec.Header().Get("Content-Type") != api.ProblemMediaType) {
		t.Fatalf("%s %s = %d %s, want %d", method, target, rec.Code, rec.Body, status)
	}
	return rec
}

func decodeReport(t *testing.T, rec *httptest.ResponseRecorder) payments.ReportView {
	t.Helper()
	var view payments.ReportView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	return view
}

func TestReportBuildResumesActiveRunForDay(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC)
	f := newReportFixture(t, at)
	worker, err := payments.NewJobWorker(t.Context(), f.store, f.clock)
	if err != nil {
		t.Fatal(err)
	}
	start, _, err := f.pack.LocalDayBounds(reportDayOne)
	if err != nil {
		t.Fatal(err)
	}
	run, err := worker.Start(t.Context(), payments.JobReportBuild, start)
	if err != nil {
		t.Fatal(err)
	}
	f.build(t, reportDayOne)
	var state string
	err = f.store.QueryRow(t.Context(), `SELECT state FROM payments.job_run WHERE id=$1`,
		run.ID).Scan(&state)
	if err != nil || state != "finished" {
		t.Fatalf("resumed run state = %q, %v", state, err)
	}
	snapshots := reportCount(t, f,
		`SELECT count(*) FROM payments.report_snapshot WHERE day=$1::date AND state='complete'`,
		reportDayOne)
	if snapshots != len(f.pack.PaymentReportKinds()) {
		t.Fatalf("resumed snapshots = %d, want %d", snapshots, len(f.pack.PaymentReportKinds()))
	}
}

func TestPaymentReportReadsLatestNamedDayAndCSV(t *testing.T) {
	t.Parallel()
	dayOneAt := time.Date(2026, 2, 1, 8, 0, 0, 0, time.UTC)
	f := newReportFixture(t, dayOneAt)
	kind := f.pack.PaymentReportKinds()[0]
	f.build(t, reportDayOne)
	old := readReportRow(t, f, kind, reportDayOne)
	insertLateClaim(t, f)
	later := f.at(t, clock.NewFixedClock(time.Date(2026, 2, 2, 8, 0, 0, 0, time.UTC)))
	later.build(t, reportDayTwo)

	h := payments.NewReportHandler(later.store, later.pack, later.clock)
	base := strings.TrimSuffix(payments.ReportsPath, "{kind}") + kind
	latest := decodeReport(t, reportGet(t, h, http.MethodGet, base, payments.RolePaymentsOfficer, http.StatusOK))
	if latest.Kind != kind || latest.Day != reportDayTwo || latest.Rows == nil {
		t.Fatalf("latest report = %+v", latest)
	}
	named := decodeReport(t, reportGet(t, h, http.MethodGet,
		base+"?day="+reportDayOne, payments.RolePaymentsOfficer, http.StatusOK))
	if named.Day != reportDayOne || named.RunID != old.runID ||
		!named.BuiltAt.Equal(old.builtAt) || string(named.Rows) != old.rows {
		t.Fatalf("named report = %+v, want snapshot %+v", named, old)
	}
	assertReportCSV(t, h, base+"?day="+reportDayOne+"&format=csv", kind, old)
	assertReportErrors(t, h, base)
}

func assertReportCSV(t *testing.T, h http.Handler, target, kind string, old reportRow) {
	t.Helper()
	rec := reportGet(t, h, http.MethodGet, target, payments.RolePaymentsOfficer, http.StatusOK)
	if !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/csv") ||
		rec.Header().Get("X-Report-Day") != reportDayOne ||
		rec.Header().Get("X-Report-Run-Id") != strconv.FormatInt(old.runID, 10) {
		t.Fatalf("CSV headers = %v", rec.Header())
	}
	builtAt := old.builtAt.UTC()
	want := "kind,day,built_at,run_id\n" + kind + "," + reportDayOne + "," +
		builtAt.Format(time.RFC3339Nano) + "," + strconv.FormatInt(old.runID, 10) + "\n"
	if rec.Body.String() != want {
		t.Fatalf("CSV body = %q, want %q", rec.Body.String(), want)
	}
}

func assertReportErrors(t *testing.T, h http.Handler, base string) {
	t.Helper()
	unknown := strings.TrimSuffix(payments.ReportsPath, "{kind}") + "unknown_kind"
	for _, tc := range []struct {
		name   string
		method string
		target string
		role   auth.Role
		status int
	}{
		{"unknown kind", http.MethodGet, unknown, payments.RolePaymentsOfficer, http.StatusNotFound},
		{"missing day", http.MethodGet, base + "?day=2026-01-30", payments.RolePaymentsOfficer, http.StatusNotFound},
		{"malformed day", http.MethodGet, base + "?day=bad", payments.RolePaymentsOfficer, http.StatusNotFound},
		{"unknown format", http.MethodGet, base + "?format=xml", payments.RolePaymentsOfficer, http.StatusUnprocessableEntity},
		{"unauthenticated", http.MethodGet, base, "", http.StatusUnauthorized},
		{"forbidden role", http.MethodGet, base, auth.RoleApplicant, http.StatusForbidden},
		{"method not allowed", http.MethodPost, base, payments.RolePaymentsOfficer, http.StatusMethodNotAllowed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := reportGet(t, h, tc.method, tc.target, tc.role, tc.status).Body.String()
			if tc.name == "unknown format" && !strings.Contains(body, "invalid_format") {
				t.Fatalf("unknown format problem = %s", body)
			}
			if tc.name == "forbidden role" && !strings.Contains(body, string(domain.ReasonRoleMissing)) {
				t.Fatalf("forbidden problem = %s", body)
			}
		})
	}
}
