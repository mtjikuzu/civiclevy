package filing_test

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const f4jCSVHeader = "employee_tin,gross_remuneration,pension_deduction,paye_withheld\n"

type f4jUploadSpec struct {
	scheduleCode *string
	fileName     string
	content      []byte
	omitCode     bool
	omitFile     bool
}

func f4jScenario(t *testing.T) (http.Handler, *store.Store, string) {
	t.Helper()
	handler, st := f4iShared(t)
	s := f4iScenarioIn(t, handler, st, "ob-f4j", "2026-12-01")
	return handler, st, s.ref
}

func f4jUploadPath(ref string) string {
	return "/api/v1/returns/" + ref + "/schedule-uploads"
}

func f4jStatusPath(ref string) string {
	return "/api/v1/schedule-uploads/" + ref
}

func f4jCode(value string) *string { return &value }

func f4jTINs(t *testing.T, count int) []string {
	t.Helper()
	rule := f1iPack(t).TINRule()
	tins := make([]string, 0, count)
	for serial := int64(1); len(tins) < count; serial++ {
		tin, skipped, err := rule.Issue(serial)
		if err != nil {
			t.Fatalf("issue TIN for serial %d: %v", serial, err)
		}
		if !skipped {
			tins = append(tins, tin)
		}
	}
	return tins
}

func f4jCSVWithTINs(tins []string) string {
	var builder strings.Builder
	builder.WriteString(f4jCSVHeader)
	for _, tin := range tins {
		builder.WriteString(tin + ",100.00,0.00,10.00\n")
	}
	return builder.String()
}

func f4jCSV(t *testing.T, count int) string {
	t.Helper()
	return f4jCSVWithTINs(f4jTINs(t, count))
}

func f4jJSONRows(t *testing.T, count int) string {
	t.Helper()
	tins := f4jTINs(t, count)
	rows := make([]map[string]string, 0, count)
	for _, tin := range tins {
		rows = append(rows, map[string]string{
			"employee_tin": tin, "gross_remuneration": "100.00",
			"pension_deduction": "0.00", "paye_withheld": "10.00",
		})
	}
	raw, _ := json.Marshal(rows)
	return string(raw)
}

func f4jMultipartBody(t *testing.T, spec f4jUploadSpec) ([]byte, string) {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if !spec.omitCode && spec.scheduleCode != nil {
		if err := writer.WriteField("schedule_code", *spec.scheduleCode); err != nil {
			t.Fatalf("write schedule_code part: %v", err)
		}
	}
	if !spec.omitFile {
		part, err := writer.CreateFormFile("file", spec.fileName)
		if err != nil {
			t.Fatalf("create file part: %v", err)
		}
		if _, err := part.Write(spec.content); err != nil {
			t.Fatalf("write file part: %v", err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close multipart writer: %v", err)
	}
	return body.Bytes(), writer.FormDataContentType()
}

func f4jSendUpload(t *testing.T, handler http.Handler, actor *auth.Principal,
	method, target string, spec *f4jUploadSpec,
) *httptest.ResponseRecorder {
	t.Helper()
	ctx := t.Context()
	if actor != nil {
		ctx = auth.WithPrincipal(ctx, *actor)
	}
	var reader *bytes.Reader
	contentType := ""
	if spec != nil {
		body, media := f4jMultipartBody(t, *spec)
		reader = bytes.NewReader(body)
		contentType = media
	} else {
		reader = bytes.NewReader([]byte("{}"))
		contentType = "application/json"
	}
	req := httptest.NewRequestWithContext(ctx, method, target, reader)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func f4jPost(t *testing.T, handler http.Handler, actor auth.Principal,
	ref string, spec f4jUploadSpec,
) *httptest.ResponseRecorder {
	t.Helper()
	return f4jSendUpload(t, handler, &actor, http.MethodPost, f4jUploadPath(ref), &spec)
}

func f4jDecodeUpload(t *testing.T, rec *httptest.ResponseRecorder, want int) filing.ScheduleUploadView {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, want, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", got)
	}
	var view filing.ScheduleUploadView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode schedule upload: %v; body=%s", err, rec.Body.String())
	}
	return view
}

func f4jReadUpload(t *testing.T, handler http.Handler, actor auth.Principal,
	ref string,
) filing.ScheduleUploadView {
	t.Helper()
	rec := f1iRequest(t, handler, actor, http.MethodGet, f4jStatusPath(ref), "")
	return f4jDecodeUpload(t, rec, http.StatusOK)
}

func f4jWaitUpload(t *testing.T, handler http.Handler, actor auth.Principal,
	ref string,
) filing.ScheduleUploadView {
	t.Helper()
	for range 2000 {
		view := f4jReadUpload(t, handler, actor, ref)
		if view.State == filing.ScheduleUploadStateComplete ||
			view.State == filing.ScheduleUploadStateFailed {
			return view
		}
		select {
		case <-t.Context().Done():
			t.Fatal("context ended while waiting for schedule upload")
		case <-time.After(5 * time.Millisecond):
		}
	}
	t.Fatal("schedule upload did not reach a terminal state")
	return filing.ScheduleUploadView{}
}

func f4jUploadCounts(t *testing.T, st *store.Store) (int, int) {
	t.Helper()
	var uploads, rows int
	if err := st.QueryRow(t.Context(),
		`SELECT (SELECT count(*) FROM schedule_upload),
		        (SELECT count(*) FROM schedule_upload_row)`).Scan(&uploads, &rows); err != nil {
		t.Fatalf("read upload counts: %v", err)
	}
	return uploads, rows
}

func f4jAssertUploadIssue(t *testing.T, issues []api.FieldError, pointer, reason string) {
	t.Helper()
	for _, issue := range issues {
		if issue.Pointer == pointer && issue.Reason == reason && issue.Detail != "" {
			return
		}
	}
	t.Fatalf("upload issues = %+v, want %s %s with detail", issues, pointer, reason)
}

func TestF4jUploadsFiveThousandRowsAndDraftHoldsThem(t *testing.T) {
	t.Parallel()
	handler, st, ref := f4jScenario(t)
	before := f1iSnapshot(t, st)
	tins := f4jTINs(t, 5000)
	content := f4jCSVWithTINs(tins)
	rec := f4jPost(t, handler, f1eOwner1(), ref, f4jUploadSpec{
		scheduleCode: f4jCode("paye_emp_list"), fileName: "employees.csv", content: []byte(content),
	})
	accepted := f4jDecodeUpload(t, rec, http.StatusAccepted)
	f4jAssertAcceptedUpload(t, rec, accepted, ref)
	if got := f1iSnapshot(t, st); got != before {
		t.Fatalf("accepting an upload changed the draft: before=%s after=%s", before, got)
	}
	done := f4jWaitUpload(t, handler, f1eOwner1(), accepted.Reference)
	if done.State != filing.ScheduleUploadStateComplete ||
		done.TotalRows != 5000 || done.ProcessedRows != 5000 ||
		done.IssueCount != 0 || len(done.Issues) != 0 {
		t.Fatalf("completed upload = %+v", done)
	}
	f4jAssertDraftHoldsRows(t, handler, ref, tins)
	f4jAssertStoredUploadRows(t, st, accepted.Reference, 5000)
	f4jAssertDuplicateUploadStoredOnce(t, handler, st, ref, accepted.Reference, content)
}

func f4jAssertAcceptedUpload(t *testing.T, rec *httptest.ResponseRecorder,
	accepted filing.ScheduleUploadView, ref string,
) {
	t.Helper()
	if !strings.HasPrefix(accepted.Reference, "upload-") ||
		accepted.Return != ref || accepted.ScheduleCode != "paye_emp_list" ||
		accepted.State != filing.ScheduleUploadStateQueued ||
		accepted.TotalRows != 5000 || accepted.ProcessedRows != 0 ||
		accepted.IssueCount != 0 || len(accepted.Issues) != 0 ||
		accepted.StatusURL != f4jStatusPath(accepted.Reference) {
		t.Fatalf("accepted upload = %+v", accepted)
	}
	if rec.Header().Get("Location") != accepted.StatusURL {
		t.Fatalf("Location = %q, want %q", rec.Header().Get("Location"), accepted.StatusURL)
	}
}

func f4jAssertDraftHoldsRows(t *testing.T, handler http.Handler,
	ref string, tins []string,
) {
	t.Helper()
	draft := f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodGet,
		"/api/v1/returns/"+ref, ""), http.StatusOK)
	rows := draft.Schedules["paye_emp_list"]
	if draft.Revision != 2 || len(rows) != len(tins) {
		t.Fatalf("draft revision=%d rows=%d, want revision 2 with %d rows",
			draft.Revision, len(rows), len(tins))
	}
	if string(rows[0]["employee_tin"]) != `"`+tins[0]+`"` ||
		string(rows[len(tins)-1]["employee_tin"]) != `"`+tins[len(tins)-1]+`"` ||
		string(rows[len(tins)-1]["paye_withheld"]) != `"10.00"` {
		t.Fatalf("draft schedule edges = %+v / %+v", rows[0], rows[len(tins)-1])
	}
}

func f4jAssertStoredUploadRows(t *testing.T, st *store.Store, uploadRef string, want int) {
	t.Helper()
	uploads, staged := f4jUploadCounts(t, st)
	if uploads != 1 || staged != want {
		t.Fatalf("stored uploads=%d rows=%d, want 1/%d", uploads, staged, want)
	}
	var distinct int
	if err := st.QueryRow(t.Context(),
		`SELECT count(DISTINCT row_no) FROM schedule_upload_row WHERE upload = $1`,
		uploadRef).Scan(&distinct); err != nil {
		t.Fatalf("count distinct staged rows: %v", err)
	}
	if distinct != want {
		t.Fatalf("distinct staged row numbers = %d, want %d", distinct, want)
	}
}

func f4jAssertDuplicateUploadStoredOnce(t *testing.T, handler http.Handler, st *store.Store,
	ref, acceptedRef, content string,
) {
	t.Helper()
	snapshot := f1iSnapshot(t, st)
	again := f4jDecodeUpload(t, f4jPost(t, handler, f1eOwner1(), ref, f4jUploadSpec{
		scheduleCode: f4jCode("paye_emp_list"), fileName: "employees.csv",
		content: []byte(content),
	}), http.StatusAccepted)
	if again.Reference != acceptedRef || again.State != filing.ScheduleUploadStateComplete {
		t.Fatalf("second upload of same file = %+v, want same completed reference", again)
	}
	if got := f1iSnapshot(t, st); got != snapshot {
		t.Fatalf("re-upload changed the draft: before=%s after=%s", snapshot, got)
	}
	uploads, staged := f4jUploadCounts(t, st)
	if uploads != 1 || staged != 5000 {
		t.Fatalf("same file stored twice: uploads=%d rows=%d", uploads, staged)
	}
}

func TestF4jReportsRowIssuesAcrossPagesAndLeavesDraftUnchanged(t *testing.T) {
	t.Parallel()
	handler, st, ref := f4jScenario(t)
	saved := f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPut,
		f1iDraftPath(ref), f1iSaveBody(1, map[string]string{
			"total_remuneration": "120000.00", "total_paye_declared": "12000.00",
		})), http.StatusOK)
	if saved.Revision != 2 {
		t.Fatalf("saved draft revision = %d, want 2", saved.Revision)
	}
	tins := f4jTINs(t, 2301)
	var builder strings.Builder
	builder.WriteString(f4jCSVHeader)
	for i, tin := range tins {
		switch i + 1 {
		case 17:
			builder.WriteString(tin + ",100.00,0.00,not-money\n")
		case 2301:
			builder.WriteString(tin + ",5.00,0.00,10.00\n")
		default:
			builder.WriteString(tin + ",100.00,0.00,10.00\n")
		}
	}
	before := f1iSnapshot(t, st)
	accepted := f4jDecodeUpload(t, f4jPost(t, handler, f1eOwner1(), ref, f4jUploadSpec{
		scheduleCode: f4jCode("paye_emp_list"), fileName: "bad.csv", content: []byte(builder.String()),
	}), http.StatusAccepted)
	if accepted.TotalRows != 2301 {
		t.Fatalf("accepted total rows = %d, want 2301", accepted.TotalRows)
	}
	done := f4jWaitUpload(t, handler, f1eOwner1(), accepted.Reference)
	if done.State != filing.ScheduleUploadStateFailed ||
		done.TotalRows != 2301 || done.ProcessedRows != 2301 ||
		done.IssueCount != 2 || len(done.Issues) != 2 {
		t.Fatalf("failed upload = %+v, want failed with two issues", done)
	}
	f4jAssertUploadIssue(t, done.Issues,
		"/schedules/paye_emp_list/rows/17/paye_withheld", "wrong_type")
	f4jAssertUploadIssue(t, done.Issues,
		"/schedules/paye_emp_list/rows/2301/paye_withheld", "row_arithmetic")
	if got := f1iSnapshot(t, st); got != before {
		t.Fatalf("failed upload changed the draft: before=%s after=%s", before, got)
	}
	_, staged := f4jUploadCounts(t, st)
	if staged != 2301 {
		t.Fatalf("staged rows = %d, want 2301", staged)
	}
}

func TestF4jRejectsBadUploadRequestsWithoutWriting(t *testing.T) {
	t.Parallel()
	handler, st, ref := f4jScenario(t)
	before := f1iSnapshot(t, st)
	cases := []struct {
		name    string
		spec    f4jUploadSpec
		pointer string
		reason  string
	}{
		{"missing schedule code", f4jUploadSpec{
			fileName: "rows.csv", content: []byte(f4jCSV(t, 1)), omitCode: true,
		}, "/schedule_code", "required"},
		{"unknown schedule code", f4jUploadSpec{
			scheduleCode: f4jCode("unknown"), fileName: "rows.csv", content: []byte(f4jCSV(t, 1)),
		}, "/schedule_code", "unknown_field"},
		{"unsupported format", f4jUploadSpec{
			scheduleCode: f4jCode("paye_emp_list"), fileName: "rows.xlsx", content: []byte(f4jCSV(t, 1)),
		}, "/file", "file_format"},
		{"invalid CSV", f4jUploadSpec{
			scheduleCode: f4jCode("paye_emp_list"), fileName: "rows.csv", content: []byte("employee_tin\n\"unterminated\n"),
		}, "/file", "file_format"},
		{"missing required CSV column", f4jUploadSpec{
			scheduleCode: f4jCode("paye_emp_list"), fileName: "rows.csv", content: []byte("employee_tin,gross_remuneration\nTIN-1,100.00\n"),
		}, "/file", "file_format"},
		{"CSV header only", f4jUploadSpec{
			scheduleCode: f4jCode("paye_emp_list"), fileName: "rows.csv", content: []byte(f4jCSVHeader),
		}, "/file", "file_format"},
		{"CSV row column count", f4jUploadSpec{
			scheduleCode: f4jCode("paye_emp_list"), fileName: "rows.csv", content: []byte(f4jCSVHeader + "TIN-1,100.00\n"),
		}, "/file", "file_format"},
		{"JSON not array", f4jUploadSpec{
			scheduleCode: f4jCode("paye_emp_list"), fileName: "rows.json", content: []byte(`{"employee_tin":"bad"}`),
		}, "/file", "file_format"},
		{"JSON empty array", f4jUploadSpec{
			scheduleCode: f4jCode("paye_emp_list"), fileName: "rows.json", content: []byte(`[]`),
		}, "/file", "file_format"},
		{"missing file part", f4jUploadSpec{
			scheduleCode: f4jCode("paye_emp_list"), omitFile: true,
		}, "/file", "file_format"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := f4jPost(t, handler, f1eOwner1(), ref, tc.spec)
			problem := f1jProblem(t, rec, http.StatusUnprocessableEntity)
			if len(problem.Errors) != 1 || problem.Errors[0].Pointer != tc.pointer ||
				problem.Errors[0].Reason != tc.reason || problem.Errors[0].Detail == "" {
				t.Fatalf("issues = %+v, want one %s %s", problem.Errors, tc.pointer, tc.reason)
			}
			if got := f1iSnapshot(t, st); got != before {
				t.Fatalf("%s changed draft: before=%s after=%s", tc.name, before, got)
			}
			if uploads, _ := f4jUploadCounts(t, st); uploads != 0 {
				t.Fatalf("%s stored %d uploads, want none", tc.name, uploads)
			}
		})
	}

	nonMultipart := f4jSendUpload(t, handler, func() *auth.Principal {
		actor := f1eOwner1()
		return &actor
	}(), http.MethodPost, f4jUploadPath(ref), nil)
	problem := f1jProblem(t, nonMultipart, http.StatusUnprocessableEntity)
	if len(problem.Errors) != 1 || problem.Errors[0].Reason != "file_format" {
		t.Fatalf("non-multipart issues = %+v, want file_format", problem.Errors)
	}
	if got := f1iSnapshot(t, st); got != before {
		t.Fatalf("non-multipart upload changed draft: before=%s after=%s", before, got)
	}
}

func f1jProblem(t *testing.T, rec *httptest.ResponseRecorder, status int) apiProblem {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, status, rec.Body.String())
	}
	var problem apiProblem
	if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil {
		t.Fatalf("decode problem: %v; body=%s", err, rec.Body.String())
	}
	if problem.Status != status || problem.Title == "" || problem.Detail == "" {
		t.Fatalf("problem = %+v, want status %d", problem, status)
	}
	return problem
}

type apiProblem struct {
	Status int             `json:"status"`
	Title  string          `json:"title"`
	Detail string          `json:"detail"`
	Errors []apiFieldError `json:"errors"`
}

type apiFieldError struct {
	Pointer string `json:"pointer"`
	Reason  string `json:"reason"`
	Detail  string `json:"detail"`
}

func TestF4jRejectsOversizeAndRowLimit(t *testing.T) {
	t.Parallel()
	_, st, ref := f4jScenario(t)
	before := f1iSnapshot(t, st)
	base := f1iPack(t)
	small := *base
	small.Filing.Uploads.MaxBytes = 20
	limited, limitedStore := f1iHandlerWithPack(t, &small)
	insertFilingView(t, limitedStore, "typereg-paye", "000000001", "principal-owner", "A", "paye")
	obligation := f1iOpenInStore(t, limited, limitedStore)
	limitedBefore := f1iSnapshot(t, limitedStore)
	over := f1jProblem(t, f4jPost(t, limited, f1eOwner1(), obligation, f4jUploadSpec{
		scheduleCode: f4jCode("paye_emp_list"), fileName: "rows.csv", content: []byte(f4jCSV(t, 1)),
	}), http.StatusUnprocessableEntity)
	if len(over.Errors) != 1 || over.Errors[0].Pointer != "/file" ||
		over.Errors[0].Reason != "file_too_large" || over.Errors[0].Detail == "" {
		t.Fatalf("oversize issues = %+v, want /file file_too_large", over.Errors)
	}
	if got := f1iSnapshot(t, limitedStore); got != limitedBefore {
		t.Fatalf("oversize upload changed draft: before=%s after=%s", limitedBefore, got)
	}

	rowLimited := f4iPackWithScheduleLimit(t, 2)
	rowHandler := filing.NewReturnHandler(st, rowLimited, f1iClock(), f1oTestOptions()...)
	problem := f1jProblem(t, f4jPost(t, rowHandler, f1eOwner1(), ref, f4jUploadSpec{
		scheduleCode: f4jCode("paye_emp_list"), fileName: "rows.csv", content: []byte(f4jCSV(t, 3)),
	}), http.StatusUnprocessableEntity)
	if len(problem.Errors) != 1 ||
		problem.Errors[0].Pointer != "/schedules/paye_emp_list" ||
		problem.Errors[0].Reason != "schedule_row_limit" || problem.Errors[0].Detail == "" {
		t.Fatalf("row limit issues = %+v, want schedule_row_limit", problem.Errors)
	}
	if got := f1iSnapshot(t, st); got != before {
		t.Fatalf("row limit upload changed draft: before=%s after=%s", before, got)
	}
	if uploads, _ := f4jUploadCounts(t, st); uploads != 0 {
		t.Fatalf("refused uploads stored %d rows", uploads)
	}
}

func f1iOpenInStore(t *testing.T, handler http.Handler, st *store.Store) string {
	t.Helper()
	insertFilingObligation(t, st, f1eObligation{
		ref: "ob-f4j-limited", registration: "typereg-paye", returnType: "paye_monthly",
		periodStart: "2026-12-01", opensOn: "2027-01-01",
		statutory: "2027-01-15", effective: "2027-01-15", state: "open",
	})
	return f1iOpenReturn(t, handler, "ob-f4j-limited").Reference
}

func TestF4jJSONUploadIsStoredOnceAndReadableByScopedStaff(t *testing.T) {
	t.Parallel()
	handler, _, ref := f4jScenario(t)
	spec := f4jUploadSpec{
		scheduleCode: f4jCode("paye_emp_list"), fileName: "rows.json", content: []byte(f4jJSONRows(t, 2)),
	}
	accepted := f4jDecodeUpload(t, f4jPost(t, handler, f1eOwner1(), ref, spec),
		http.StatusAccepted)
	done := f4jWaitUpload(t, handler, f1eOwner1(), accepted.Reference)
	if done.State != filing.ScheduleUploadStateComplete || done.TotalRows != 2 ||
		done.ProcessedRows != 2 || done.IssueCount != 0 {
		t.Fatalf("JSON upload = %+v, want complete with two rows", done)
	}
	staff := auth.Principal{
		ID: "principal-checker-a", Roles: []auth.Role{auth.RoleChecker},
		Office: "A", Offices: []auth.Office{"A"}, Segments: []string{"small"},
	}
	read := f4jReadUpload(t, handler, staff, accepted.Reference)
	if read.Reference != accepted.Reference || read.State != filing.ScheduleUploadStateComplete {
		t.Fatalf("staff read upload = %+v", read)
	}
	f1iAssertProblem(t, f1iRequest(t, handler, f1eOwner2(), http.MethodGet,
		f4jStatusPath(accepted.Reference), ""), http.StatusNotFound, "", "")
	f1iAssertProblem(t, f1iRequest(t, handler, f1iCheckerB(), http.MethodGet,
		f4jStatusPath(accepted.Reference), ""), http.StatusNotFound, "", "")
	f1iAssertProblem(t, f1iRequest(t, handler, f1eOwner1(), http.MethodGet,
		f4jStatusPath("upload-missing"), ""), http.StatusNotFound, "", "")
	unauth := f1iRequestNoPrincipal(t, handler, http.MethodGet,
		f4jStatusPath(accepted.Reference), "")
	if unauth.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status read = %d, want 401", unauth.Code)
	}
	wrongMethod := f1iRequest(t, handler, f1eOwner1(), http.MethodPost,
		f4jStatusPath(accepted.Reference), "{}")
	if wrongMethod.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST status read = %d, want 405", wrongMethod.Code)
	}
	wrongCreateMethod := f1iRequest(t, handler, f1eOwner1(), http.MethodGet,
		f4jUploadPath(ref), "")
	if wrongCreateMethod.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET create path = %d, want 405", wrongCreateMethod.Code)
	}
}

func TestF4jSubmissionAndDraftDeleteRefusedWhileUploadRuns(t *testing.T) {
	t.Parallel()
	handler, st, ref := f4jScenario(t)
	f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPut,
		f1iDraftPath(ref), f1iSaveBody(1, map[string]string{
			"total_remuneration": "1200.00", "total_paye_declared": "120.00",
		})), http.StatusOK)
	insertRunningUpload(t, st, ref)
	before := f1iSnapshot(t, st)
	problem := f1jProblem(t, f1lSubmit(t, handler, f1eOwner1(), ref, `{}`, "f4j-submit"),
		http.StatusConflict)
	if len(problem.Errors) != 1 || problem.Errors[0].Pointer != "/schedule_uploads" ||
		problem.Errors[0].Reason != "upload_in_progress" || problem.Errors[0].Detail == "" {
		t.Fatalf("refused submission issues = %+v, want upload_in_progress", problem.Errors)
	}
	f1iAssertProblem(t, f1lSubmit(t, handler, f1eOwner1(), ref, `{}`, "f4j-submit-2"),
		http.StatusConflict, "/schedule_uploads", "upload_in_progress")
	if got := f1iSnapshot(t, st); got != before {
		t.Fatalf("refused submission changed state: before=%s after=%s", before, got)
	}
	uploadConflict := f1jProblem(t, f4jPost(t, handler, f1eOwner1(), ref, f4jUploadSpec{
		scheduleCode: f4jCode("paye_emp_list"), fileName: "rows.csv", content: []byte(f4jCSV(t, 1)),
	}), http.StatusConflict)
	if len(uploadConflict.Errors) != 1 ||
		uploadConflict.Errors[0].Reason != "upload_in_progress" {
		t.Fatalf("second upload issues = %+v, want upload_in_progress", uploadConflict.Errors)
	}
	deleteProblem := f1jProblem(t, f1iRequest(t, handler, f1eOwner1(), http.MethodDelete,
		f1iDraftPath(ref), ""), http.StatusConflict)
	if len(deleteProblem.Errors) != 1 ||
		deleteProblem.Errors[0].Reason != "upload_in_progress" {
		t.Fatalf("delete draft issues = %+v, want upload_in_progress", deleteProblem.Errors)
	}
}

func insertRunningUpload(t *testing.T, st *store.Store, ref string) {
	t.Helper()
	digest := strings.Repeat("a", 64)
	if _, err := st.Exec(t.Context(),
		`INSERT INTO schedule_upload
		 (reference, "return", schedule_code, definition_version, state, file_name,
		  content_type, file_format, file_digest, file_bytes, total_rows,
		  processed_rows, issue_count, created_by, created_at)
		 VALUES ('upload-running', $1, 'paye_emp_list', 1, 'running', 'rows.csv',
		         'text/csv', 'csv', $2, $3, 1, 0, 0, 'principal-owner', $4)`,
		ref, digest, []byte(f4jCSV(t, 1)), f1iInstant); err != nil {
		t.Fatalf("insert running upload: %v", err)
	}
}
