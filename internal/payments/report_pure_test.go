package payments

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func reportPack(kinds ...string) *countrypack.Pack {
	return &countrypack.Pack{Timezone: "UTC", Payments: countrypack.PaymentsPolicy{
		Reports: countrypack.PaymentsReportsPolicy{Kinds: kinds},
	}}
}

func TestNextReportKindWalksPackOrder(t *testing.T) {
	t.Parallel()
	pack := reportPack("one", "two", "three")
	for _, tc := range []struct {
		name   string
		pack   *countrypack.Pack
		after  string
		want   string
		found  bool
		failed bool
	}{
		{"first", pack, "", "one", true, false},
		{"middle", pack, "one", "two", true, false},
		{"last", pack, "three", "", false, false},
		{"unknown checkpoint", pack, "missing", "", false, true},
		{"empty pack", reportPack(), "", "", false, true},
		{"nil pack", nil, "", "", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			kind, found, err := nextReportKind(tc.pack, tc.after)
			if (err != nil) != tc.failed || kind != tc.want || found != tc.found {
				t.Fatalf("nextReportKind(%q) = %q, %t, %v; want %q, %t, failed %t",
					tc.after, kind, found, err, tc.want, tc.found, tc.failed)
			}
		})
	}
}

func TestFormatReportViewChecksCompleteAndRows(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	rows := json.RawMessage(`[{"label":"received","amount":"100.00"}]`)
	snap := ReportSnapshot{
		Kind: "receipts", Day: "2026-01-31", State: reportStateComplete,
		PackVersion: "EXAMPLE-1", RunID: 7, Rows: rows, BuiltAt: &at, Revision: 2,
	}
	view, err := formatReportView(snap)
	if err != nil || view.Kind != snap.Kind || view.Day != snap.Day ||
		!view.BuiltAt.Equal(at) || view.RunID != 7 || !reflect.DeepEqual(view.Rows, rows) {
		t.Fatalf("formatted view = %+v, %v", view, err)
	}
	empty := snap
	empty.Rows = json.RawMessage("null")
	if got, err := formatReportView(empty); err != nil || string(got.Rows) != reportEmptyRows {
		t.Fatalf("null rows = %s, %v", got.Rows, err)
	}
	if rows, err := normalizeReportRows(nil); err != nil || string(rows) != reportEmptyRows {
		t.Fatalf("nil rows = %s, %v", rows, err)
	}
	for _, tc := range []struct {
		name string
		edit func(*ReportSnapshot)
	}{
		{"building", func(s *ReportSnapshot) { s.State = reportStateBuilding }},
		{"missing built_at", func(s *ReportSnapshot) { s.BuiltAt = nil }},
		{"malformed rows", func(s *ReportSnapshot) { s.Rows = json.RawMessage(`{"label":"received"}`) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			broken := snap
			tc.edit(&broken)
			if _, err := formatReportView(broken); err == nil {
				t.Fatal("invalid snapshot was formatted")
			}
		})
	}
}

func TestEncodeReportCSVFlatRowsAndEmptyMetadata(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	view := ReportView{Kind: "receipts", Day: "2026-01-31", BuiltAt: at, RunID: 7,
		Rows: json.RawMessage(reportEmptyRows)}
	empty, err := encodeReportCSV(view)
	if err != nil || string(empty) !=
		"kind,day,built_at,run_id\nreceipts,2026-01-31,2026-02-01T00:00:00Z,7\n" {
		t.Fatalf("empty CSV = %q, %v", empty, err)
	}
	view.Rows = json.RawMessage(`[{"label":"received","amount":"100.00","count":2,
		"ok":true,"extra":{"a":1},"absent":null,"day":"ignored"}]`)
	data, err := encodeReportCSV(view)
	want := "kind,day,built_at,run_id,absent,amount,count,extra,label,ok\n" +
		`receipts,2026-01-31,2026-02-01T00:00:00Z,7,,100.00,2,"{""a"":1}",received,true` + "\n"
	if err != nil || string(data) != want {
		t.Fatalf("rows CSV = %q, %v; want %q", data, err, want)
	}
	if got := reportCSVValue(json.Number("12.50")); got != "12.50" {
		t.Fatalf("number CSV value = %q", got)
	}
	view.Rows = json.RawMessage(`{"label":"received"}`)
	if _, err := encodeReportCSV(view); err == nil {
		t.Fatal("object rows were encoded as CSV")
	}
	if got, err := decodeReportRows(nil); err != nil || got != nil {
		t.Fatalf("nil rows = %v, %v", got, err)
	}
}

func TestRequestReportDayAndFormat(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		target  string
		accept  string
		day     string
		dayOK   bool
		format  string
		formatE error
	}{
		{"default", "/api/v1/payment-reports/receipts", "", "", true, reportFormatJSON, nil},
		{"named day", "/api/v1/payment-reports/receipts?day=2026-01-31", "", "2026-01-31", true, reportFormatJSON, nil},
		{"as of alias", "/api/v1/payment-reports/receipts?as_of=2026-01-31", "", "2026-01-31", true, reportFormatJSON, nil},
		{"bad day", "/api/v1/payment-reports/receipts?day=31-01-2026", "", "", false, reportFormatJSON, nil},
		{"short day", "/api/v1/payment-reports/receipts?day=2026-1-3", "", "", false, reportFormatJSON, nil},
		{"format csv", "/api/v1/payment-reports/receipts?format=csv", "", "", true, reportFormatCSV, nil},
		{"accept csv", "/api/v1/payment-reports/receipts", "text/csv", "", true, reportFormatCSV, nil},
		{"accept application csv", "/api/v1/payment-reports/receipts", "application/csv; charset=utf-8", "", true, reportFormatCSV, nil},
		{"accept zero quality", "/api/v1/payment-reports/receipts", "text/csv;q=0, application/json", "", true, reportFormatJSON, nil},
		{"accept ignored", "/api/v1/payment-reports/receipts", "application/json, text/html", "", true, reportFormatJSON, nil},
		{"unknown format", "/api/v1/payment-reports/receipts?format=xml", "", "", true, "", errReportFormatUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, tc.target, nil)
			if tc.accept != "" {
				req.Header.Set("Accept", tc.accept)
			}
			day, dayOK := requestReportDay(req)
			format, formatErr := requestReportFormat(req)
			if day != tc.day || dayOK != tc.dayOK || format != tc.format ||
				!errors.Is(formatErr, tc.formatE) {
				t.Fatalf("request = %q/%t, %q/%v; want %q/%t, %q/%v",
					day, dayOK, format, formatErr, tc.day, tc.dayOK, tc.format, tc.formatE)
			}
		})
	}
	if acceptsCSV("not-a-media-type") {
		t.Fatal("malformed Accept header selected CSV")
	}
}

func TestReportDayAndBuildDependencyChecks(t *testing.T) {
	t.Parallel()
	for day, valid := range map[string]bool{
		"2026-01-31": true, "2026-02-29": false, "31-01-2026": false, "": false,
	} {
		err := validateReportDay(day)
		if (err == nil) != valid {
			t.Fatalf("validateReportDay(%q) = %v, valid %t", day, err, valid)
		}
	}
	var build ReportBuild
	if build.Name() != JobReportBuild {
		t.Fatalf("report build name = %q", build.Name())
	}
	if err := build.RunDaily(t.Context(), ""); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("RunDaily without dependencies = %v", err)
	}
	if err := build.Build(t.Context(), "2026-01-31"); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("Build without dependencies = %v", err)
	}
	pack := reportPack("receipts")
	now := time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC)
	noStore := ReportBuild{Pack: pack, Clock: clock.NewFixedClock(now)}
	if err := noStore.RunDaily(t.Context(), ""); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("RunDaily without store = %v", err)
	}
	badZone := reportPack("receipts")
	badZone.Timezone = "Invalid/Zone"
	if err := (ReportBuild{Pack: badZone, Clock: clock.NewFixedClock(now)}).
		RunDaily(t.Context(), ""); err == nil {
		t.Fatal("RunDaily accepted an invalid pack timezone")
	}
	invalidDay := ReportBuild{Store: &Store{}, Pack: pack, Clock: clock.NewFixedClock(now)}
	if err := invalidDay.Build(t.Context(), "bad-day"); err == nil {
		t.Fatal("Build accepted an invalid day")
	}
	if NewReportHandler(nil, pack, nil) == nil {
		t.Fatal("NewReportHandler with nil clock returned no handler")
	}
	handler := reportHandler{store: &Store{}, pack: pack}
	principal := auth.Principal{ID: "reader", Roles: []auth.Role{auth.Role(RolePaymentsOfficer)}}
	if _, err := handler.read(t.Context(), principal, "request", reportQuery{kind: "receipts"}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("read without clock = %v", err)
	}
	noStoreHandler := reportHandler{pack: pack, clock: clock.NewFixedClock(now)}
	if _, err := noStoreHandler.read(t.Context(), principal, "request", reportQuery{kind: "receipts"}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("read without store = %v", err)
	}
}

func TestReportBuildItemStopsAfterLastKind(t *testing.T) {
	t.Parallel()
	finished := ReportBuild{Pack: reportPack("receipts")}
	if key, err := finished.item("2026-01-31")(t.Context(), nil, JobRun{Checkpoint: "receipts"}); key != "" || err != nil {
		t.Fatalf("finished item = %q, %v", key, err)
	}
	empty := ReportBuild{Pack: reportPack()}
	if _, err := empty.item("2026-01-31")(t.Context(), nil, JobRun{}); err == nil {
		t.Fatal("empty pack item was accepted")
	}
}

func TestWriteReportCSVRejectsMalformedStoredRows(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequestWithContext(
		api.WithRequestID(t.Context(), "request"), http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	writeReportCSV(rec, req, ReportView{Kind: "receipts", Day: "2026-01-31",
		Rows: json.RawMessage(`{"label":"received"}`)})
	if rec.Code != http.StatusInternalServerError ||
		rec.Header().Get("Content-Type") != api.ProblemMediaType {
		t.Fatalf("malformed CSV response = %d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
}

func TestPaymentReportRoleMembership(t *testing.T) {
	t.Parallel()
	if !hasPaymentStaffRole(auth.Principal{Roles: []auth.Role{auth.Role(RoleCashier)}}) {
		t.Fatal("Payments staff role was denied")
	}
	if hasPaymentStaffRole(auth.Principal{Roles: []auth.Role{auth.RoleApplicant}}) {
		t.Fatal("non-Payments role was accepted")
	}
}
