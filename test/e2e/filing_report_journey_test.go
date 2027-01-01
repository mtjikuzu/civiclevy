package e2e

import (
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/filing"
)

func j37OrganisationProfile() map[string]any {
	profile := validOrganisationProfile()
	profile["subtype"] = "private_company"
	profile["legal_form"] = "private_company"
	profile["employee_count"] = 3
	profile["financial_year_end"] = "12-31"
	return profile
}

func j37Obligation(t *testing.T, a *app, token, registration, periodStart string) filing.ObligationView {
	t.Helper()
	resp := journeyCall(t, a, "list registration obligations", http.MethodGet,
		"/api/v1/registrations/"+registration+"/obligations", token, "")
	page := journeyDecodeResponse[filing.ObligationPage](t,
		"list registration obligations", resp, http.StatusOK)
	for _, item := range page.Obligations {
		if item.PeriodStart == periodStart {
			return item
		}
	}
	t.Fatalf("registration %s has no obligation starting %s: %+v",
		registration, periodStart, page.Obligations)
	return filing.ObligationView{}
}

func j37FileVAT(t *testing.T, a *app, obligation filing.ObligationView, key string) {
	t.Helper()
	opened := filingSaveCleanDraft(t, a, testTokenApplicant1, obligation.Reference)
	submitted := a.filingSubmitCall(t, "owner files VAT return", http.MethodPost,
		"/api/v1/returns/"+opened.Reference+"/submission", testTokenApplicant1, "{}", key)
	version := journeyDecodeResponse[filing.ReturnVersionView](t, "owner files VAT return",
		submitted, http.StatusCreated)
	if version.State != filing.ReturnStateSubmitted || version.FiledOn == "" {
		t.Fatalf("filed VAT version = %+v, want submitted with a filing day", version)
	}
}

func j37ReportState(t *testing.T, a *app) string {
	t.Helper()
	return readJSONString(t, a.filingStore,
		`SELECT (SELECT count(*)::text FROM filing.performance_snapshot) || ':' ||
		        (SELECT count(*)::text FROM filing.performance_snapshot_row) || ':' ||
		        (SELECT count(*)::text FROM filing.performance_snapshot_channel)`)
}

func j37ReadReport(t *testing.T, a *app, token, query string) httpResult {
	t.Helper()
	return journeyCall(t, a, "read filing performance report", http.MethodGet,
		filing.FilingPerformanceReportPath+query, token, "")
}

func j37AssertGroup(t *testing.T, report filing.PerformanceReport, taxType string,
	want map[string][2]int64,
) string {
	t.Helper()
	segment := ""
	for _, row := range report.Rows {
		if row.TaxType != taxType {
			continue
		}
		if segment == "" {
			segment = row.Segment
		}
		if row.Segment != segment {
			t.Fatalf("tax type %s has more than one segment: %q and %q", taxType, segment, row.Segment)
		}
	}
	if segment == "" {
		t.Fatalf("report has no %s rows", taxType)
	}
	got := make(map[string][2]int64)
	for _, row := range report.Rows {
		if row.TaxType == taxType {
			got[row.Measure] = [2]int64{row.Numerator, row.Denominator}
		}
	}
	if len(got) != len(want) {
		t.Fatalf("tax type %s measures = %d, want %d: %+v", taxType, len(got), len(want), got)
	}
	for measure, ratio := range want {
		if got[measure] != ratio {
			t.Fatalf("tax type %s measure %s = %v, want %v", taxType, measure, got[measure], ratio)
		}
	}
	return segment
}

func j37AssertRefusal(t *testing.T, resp httpResult, wantStatus int,
	pointer, reason string,
) {
	t.Helper()
	problem := journeyProblemResponse(t, "refused filing performance report", resp, wantStatus)
	if len(problem.Errors) != 1 {
		t.Fatalf("refusal errors = %+v, want one issue", problem.Errors)
	}
	issue := problem.Errors[0]
	if issue.Pointer != pointer || issue.Reason != reason || issue.Detail == "" {
		t.Fatalf("refusal issue = %+v, want %s %s with detail", issue, pointer, reason)
	}
}

func j37SeedClosedQuarter(t *testing.T, a *app) time.Time {
	t.Helper()
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{
		Kind: "organisation", Profile: j37OrganisationProfile(),
	})
	vat := activateVAT(t, a, fx, "", "")
	a.dispatchPass(t)

	clk := newFilingClock(t, a)
	clk.toDay("2027-01-05")
	december := j37Obligation(t, a, testTokenApplicant1, vat.Reference, "2026-12-15")
	if december.EffectiveDueDate != "2027-01-20" || december.State != filing.ObligationOpen {
		t.Fatalf("December VAT obligation = %+v, want open due 2027-01-20", december)
	}
	j37FileVAT(t, a, december, "j37-december")

	clk.toDay("2027-02-25")
	january := j37Obligation(t, a, testTokenApplicant1, vat.Reference, "2027-01-01")
	if january.EffectiveDueDate != "2027-02-22" || january.State != filing.ObligationOverdue {
		t.Fatalf("January VAT obligation = %+v, want overdue due 2027-02-22", january)
	}
	j37FileVAT(t, a, january, "j37-january")

	j37FilePaper(t, a, clk, vat.Reference, fx.TIN)
	clk.toDay("2027-04-05")
	return time.Date(2027, time.April, 5, 2, 0, 0, 0, time.UTC)
}

func j37FilePaper(t *testing.T, a *app, clk *filingClock, registration, tin string) {
	t.Helper()
	const stamp = "2027-03-05"
	clk.toDay(stamp)
	february := j37Obligation(t, a, testTokenApplicant1, registration, "2027-02-01")
	doc := filingReceivePaperBatch(t, a, february, tin, stamp)
	clk.atLocal("2027-03-09", "10:00:00")
	for _, actor := range []string{filingJ40CaptureA, filingJ40CaptureB} {
		resp := journeyStepRequest(t, a, "capture VAT", http.MethodPost,
			"/api/v1/paper-documents/"+doc.Reference+"/capture-attempts", actor,
			map[string]any{"fields": filingJ30Fields("6000.00")})
		journeyStatus(t, "capture VAT", resp, http.StatusOK)
	}
	ref := j14CapturedReturn(t, a, doc.Reference)
	clk.atLocal("2027-03-11", "09:00:00")
	filingJ30DispatchUntil(t, a, "paper VAT posts", func() bool {
		return filingJ30VersionState(t, a, ref, 1) == filing.ReturnStatePosted
	})
}

func j37AssertClosedQuarter(t *testing.T, a *app, cutoff time.Time) httpResult {
	t.Helper()
	reportResp := j37ReadReport(t, a, testTokenAuditorA, "?period=2027-Q1")
	report := journeyDecodeResponse[filing.PerformanceReport](t,
		"read closed quarter report", reportResp, http.StatusOK)
	if report.Period != "2027-Q1" || !report.Cutoff.Equal(cutoff) ||
		!report.BuiltAt.Equal(cutoff) || report.Provisional {
		t.Fatalf("closed quarter report = %+v, want non-provisional cutoff %s", report, cutoff)
	}
	if len(report.Rows) == 0 {
		t.Fatal("closed quarter report has no rows")
	}
	for _, row := range report.Rows {
		if row.Period != "2027-Q1" || !row.Cutoff.Equal(cutoff) {
			t.Fatalf("report row = %+v, want period 2027-Q1 cutoff %s", row, cutoff)
		}
	}
	vatSegment := j37AssertGroup(t, report, "vat", map[string][2]int64{
		filing.PerformanceMeasureObligationsDue:          {3, 3},
		filing.PerformanceMeasureFiledOnTime:             {2, 3},
		filing.PerformanceMeasureFiledLate:               {1, 3},
		filing.PerformanceMeasureUnfiled:                 {0, 3},
		filing.PerformanceMeasureFiledElectronically:     {2, 3},
		filing.PerformanceMeasureNil:                     {0, 3},
		filing.PerformanceMeasureChronicNilRegistrations: {0, 3},
		filing.PerformanceMeasureAutoCorrected:           {0, 3},
		filing.PerformanceMeasureDeemed:                  {0, 3},
		filing.PerformanceMeasureDeemedReplaced:          {0, 3},
	})
	j37AssertGroup(t, report, "paye", map[string][2]int64{
		filing.PerformanceMeasureObligationsDue:          {3, 3},
		filing.PerformanceMeasureFiledOnTime:             {0, 3},
		filing.PerformanceMeasureFiledLate:               {0, 3},
		filing.PerformanceMeasureUnfiled:                 {3, 3},
		filing.PerformanceMeasureFiledElectronically:     {0, 3},
		filing.PerformanceMeasureNil:                     {0, 3},
		filing.PerformanceMeasureChronicNilRegistrations: {0, 3},
		filing.PerformanceMeasureAutoCorrected:           {0, 3},
		filing.PerformanceMeasureDeemed:                  {0, 3},
		filing.PerformanceMeasureDeemedReplaced:          {0, 3},
	})
	j37AssertChannels(t, report, vatSegment)
	j37AssertFilteredReport(t, a, vatSegment, cutoff)
	return reportResp
}

func j37AssertChannels(t *testing.T, report filing.PerformanceReport, segment string) {
	t.Helper()
	if len(report.ChannelRows) != 1 {
		t.Fatalf("channel rows = %+v, want one VAT group", report.ChannelRows)
	}
	want := filing.PerformanceChannelRow{
		TaxType: "vat", Segment: segment, Office: "A", ReturnType: "vat_monthly",
		Electronic: 2, Filed: 3, ByChannel: map[string]int64{"api": 2, "counter": 1},
		CaptureDays: 4, CaptureCount: 1, PostingDays: 6, PostingCount: 1,
	}
	if got := report.ChannelRows[0]; !reflect.DeepEqual(got, want) {
		t.Fatalf("VAT channels and turnaround = %+v, want %+v", got, want)
	}
}

func j37AssertFilteredReport(t *testing.T, a *app, segment string, cutoff time.Time) {
	t.Helper()
	filtered := journeyDecodeResponse[filing.PerformanceReport](t,
		"filter report by tax type and segment",
		j37ReadReport(t, a, testTokenAuditorA,
			"?period=2027-Q1&tax_type=vat&segment="+segment), http.StatusOK)
	j37AssertChannels(t, filtered, segment)
	if len(filtered.Rows) != 10 {
		t.Fatalf("filtered report rows = %d, want 10", len(filtered.Rows))
	}
	for _, row := range filtered.Rows {
		if row.TaxType != "vat" || row.Segment != segment || !row.Cutoff.Equal(cutoff) {
			t.Fatalf("filtered row = %+v, want vat/%s cutoff %s", row, segment, cutoff)
		}
	}
}

func j37AssertOpenQuarter(t *testing.T, a *app, cutoff time.Time) {
	t.Helper()
	open := journeyDecodeResponse[filing.PerformanceReport](t,
		"read open quarter report",
		j37ReadReport(t, a, testTokenAuditorA, "?period=2027-Q2"), http.StatusOK)
	if open.Period != "2027-Q2" || !open.Provisional || !open.Cutoff.Equal(cutoff) {
		t.Fatalf("open quarter report = %+v, want provisional cutoff %s", open, cutoff)
	}
}

func j37AssertRefusals(t *testing.T, a *app, reportResp httpResult) {
	t.Helper()
	before := j37ReportState(t, a)
	beforeBody := string(reportResp.Body)
	missing := j37ReadReport(t, a, testTokenAuditorA, "?period=2026-Q4")
	j37AssertRefusal(t, missing, http.StatusConflict, "/period", "report_not_ready")
	if j37ReportState(t, a) != before {
		t.Fatalf("409 report_not_ready changed snapshots")
	}
	applicant := j37ReadReport(t, a, testTokenApplicant1, "?period=2027-Q1")
	j37AssertRefusal(t, applicant, http.StatusForbidden, "/roles", "role_missing")
	if j37ReportState(t, a) != before {
		t.Fatalf("403 role_missing changed snapshots")
	}
	after := j37ReadReport(t, a, testTokenAuditorA, "?period=2027-Q1")
	if after.Status != http.StatusOK || string(after.Body) != beforeBody {
		t.Fatalf("refusals changed the closed quarter report: status=%d", after.Status)
	}
}

// TestFilingJ37PerformanceReportThroughHTTP proves F6j and F7r on the production
// build: an auditor reads the latest complete snapshot for a closed quarter
// with exact numerators and denominators by tax type and segment, an open
// quarter is marked provisional, a missing snapshot answers 409
// report_not_ready, and applicant or other-role tokens are refused with 403
// role_missing without changing the stored snapshots.
func TestFilingJ37PerformanceReportThroughHTTP(t *testing.T) {
	t.Parallel()
	a := startAppWithSteppedDelivery(t, newTestDatabase(t, "filingj37").url)
	cutoff := j37SeedClosedQuarter(t, a)
	reportResp := j37AssertClosedQuarter(t, a, cutoff)
	j37AssertOpenQuarter(t, a, cutoff)
	j37AssertRefusals(t, a, reportResp)
	supervisor := j37ReadReport(t, a, testTokenSupervisorB, "?period=2027-Q1")
	journeyDecodeResponse[filing.PerformanceReport](t,
		"supervisor reads report", supervisor, http.StatusOK)
	a.finishDelivery(t)
}
