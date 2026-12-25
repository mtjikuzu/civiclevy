package filing_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"reflect"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const f4gCleanCSV = "box_01_std_sales,box_02_output_vat,box_03_input_vat," +
	"box_04_import_vat,box_05_net_tax_due\n" +
	"250000.00,25000.00,9000.00,1000.00,15000.00\n"

type f4gImportRequest struct {
	revision *string
	fileName string
	media    string
	content  []byte
	omitFile bool
}

func f4gImportDraft(t *testing.T, handler http.Handler, actor auth.Principal,
	ref string, spec f4gImportRequest,
) *httptest.ResponseRecorder {
	t.Helper()
	body, contentType := f4gMultipartBody(t, spec)
	return f4gSendImport(t, handler, &actor, ref, body, contentType)
}

func f4gMultipartBody(t *testing.T, spec f4gImportRequest) ([]byte, string) {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if spec.revision != nil {
		if err := writer.WriteField("revision", *spec.revision); err != nil {
			t.Fatalf("write revision part: %v", err)
		}
	}
	if !spec.omitFile {
		header := make(textproto.MIMEHeader)
		header.Set("Content-Disposition", fmt.Sprintf(
			`form-data; name="file"; filename="%s"`, spec.fileName))
		if spec.media != "" {
			header.Set("Content-Type", spec.media)
		}
		part, err := writer.CreatePart(header)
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

func f4gSendImport(t *testing.T, handler http.Handler, actor *auth.Principal,
	ref string, body []byte, contentType string,
) *httptest.ResponseRecorder {
	t.Helper()
	ctx := t.Context()
	if actor != nil {
		ctx = auth.WithPrincipal(ctx, *actor)
	}
	req := httptest.NewRequestWithContext(ctx, http.MethodPost,
		f4gImportPath(ref), bytes.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func f4gImportPath(ref string) string {
	return "/api/v1/returns/" + ref + "/draft-imports"
}

func f4gString(value string) *string { return &value }

func f4gProblem(t *testing.T, rec *httptest.ResponseRecorder, status int) api.Problem {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, status, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != api.ProblemMediaType {
		t.Fatalf("Content-Type = %q, want %q", got, api.ProblemMediaType)
	}
	var problem api.Problem
	if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil {
		t.Fatalf("decode problem: %v; body=%s", err, rec.Body.String())
	}
	if problem.Status != status || problem.Title == "" || problem.Detail == "" {
		t.Fatalf("problem = %+v, want status %d with title and detail", problem, status)
	}
	return problem
}

func f4gAssertIssue(t *testing.T, problems []api.FieldError, pointer, reason string) {
	t.Helper()
	for _, issue := range problems {
		if issue.Pointer == pointer && issue.Reason == reason && issue.Detail != "" {
			return
		}
	}
	t.Fatalf("issues = %+v, want %s %s with detail", problems, pointer, reason)
}

func f4gAssertUnchanged(t *testing.T, st *store.Store, before, name string) {
	t.Helper()
	if after := f1iSnapshot(t, st); after != before {
		t.Fatalf("%s changed stored state: before=%s after=%s", name, before, after)
	}
}

func TestF4gImportsJSONAndCSVAndReportsIssuesByRowAndColumn(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandler(t)
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-1", "2026-12-01", "2027-01-01", "open")
	opened := f1iOpenReturn(t, handler, "ob-1")
	ref := opened.Reference

	jsonView := f1iDecodeReturn(t, f4gImportDraft(t, handler, f1eOwner1(), ref,
		f4gImportRequest{
			revision: f4gString("1"), fileName: "draft.json",
			media: "application/json", content: []byte(f1jCleanDraft),
		}), http.StatusOK)
	if jsonView.Revision != 2 || jsonView.UpdatedBy != "principal-owner" ||
		len(jsonView.Fields) != 5 ||
		string(jsonView.Fields["box_01_std_sales"]) != `"250000.00"` ||
		string(jsonView.Fields["box_05_net_tax_due"]) != `"15000.00"` {
		t.Fatalf("JSON import view = %+v", jsonView)
	}

	shuffledCSV := "box_03_input_vat,box_01_std_sales,box_02_output_vat," +
		"box_04_import_vat,box_05_net_tax_due\r\n" +
		"9000.00,250000.00,25000.00,1000.00,15000.00\r\n"
	csvView := f1iDecodeReturn(t, f4gImportDraft(t, handler, f1eOwner1(), ref,
		f4gImportRequest{
			revision: f4gString("2"), fileName: "draft.csv",
			media: "text/csv", content: []byte(shuffledCSV),
		}), http.StatusOK)
	if csvView.Revision != 3 || len(csvView.Fields) != 5 ||
		string(csvView.Fields["box_03_input_vat"]) != `"9000.00"` {
		t.Fatalf("CSV import view = %+v", csvView)
	}

	before := f1iSnapshot(t, st)
	jsonBad := f4gProblem(t, f4gImportDraft(t, handler, f1eOwner1(), ref,
		f4gImportRequest{
			revision: f4gString("3"), fileName: "bad.json",
			media: "application/json",
			content: []byte(`{"box_01_std_sales":"10.005",` +
				`"box_02_output_vat":"1.00","box_99":"x"}`),
		}), http.StatusUnprocessableEntity)
	if len(jsonBad.Errors) != 2 {
		t.Fatalf("JSON shape issues = %+v, want exactly two", jsonBad.Errors)
	}
	f4gAssertIssue(t, jsonBad.Errors, "/fields/box_01_std_sales", "excess_precision")
	f4gAssertIssue(t, jsonBad.Errors, "/fields/box_99", "unknown_field")
	f4gAssertUnchanged(t, st, before, "refused JSON shape")

	csvBad := f4gProblem(t, f4gImportDraft(t, handler, f1eOwner1(), ref,
		f4gImportRequest{
			revision: f4gString("3"), fileName: "bad.csv", media: "text/csv",
			content: []byte("box_01_std_sales,box_02_output_vat,box_03_input_vat," +
				"box_04_import_vat,box_05_net_tax_due\n" +
				"10.005,25000.00,abc,1000.00,15000.00\n"),
		}), http.StatusUnprocessableEntity)
	if len(csvBad.Errors) != 2 {
		t.Fatalf("CSV shape issues = %+v, want exactly two", csvBad.Errors)
	}
	f4gAssertIssue(t, csvBad.Errors, "/rows/2/columns/box_01_std_sales", "excess_precision")
	f4gAssertIssue(t, csvBad.Errors, "/rows/2/columns/box_03_input_vat", "wrong_type")
	f4gAssertUnchanged(t, st, before, "refused CSV shape")

	shortRow := f4gProblem(t, f4gImportDraft(t, handler, f1eOwner1(), ref,
		f4gImportRequest{
			revision: f4gString("3"), fileName: "short.csv", media: "text/csv",
			content: []byte("box_01_std_sales,box_02_output_vat,box_03_input_vat," +
				"box_04_import_vat,box_05_net_tax_due\n" +
				"250000.00,25000.00,9000.00,1000.00\n"),
		}), http.StatusUnprocessableEntity)
	if len(shortRow.Errors) != 1 ||
		shortRow.Errors[0].Pointer != "/rows/2/columns/box_05_net_tax_due" ||
		shortRow.Errors[0].Reason != "row_malformed" || shortRow.Errors[0].Detail == "" {
		t.Fatalf("short row issues = %+v, want /rows/2/columns/box_05_net_tax_due row_malformed",
			shortRow.Errors)
	}
	f4gAssertUnchanged(t, st, before, "refused short CSV row")

	badQuote := f4gProblem(t, f4gImportDraft(t, handler, f1eOwner1(), ref,
		f4gImportRequest{
			revision: f4gString("3"), fileName: "quote.csv", media: "text/csv",
			content: []byte("box_01_std_sales\n\"unterminated\n"),
		}), http.StatusUnprocessableEntity)
	if len(badQuote.Errors) != 1 || badQuote.Errors[0].Reason != "row_malformed" ||
		!strings.HasPrefix(badQuote.Errors[0].Pointer, "/rows/2/columns/") ||
		badQuote.Errors[0].Detail == "" {
		t.Fatalf("bad quote issues = %+v, want row_malformed at row 2 column", badQuote.Errors)
	}
	f4gAssertUnchanged(t, st, before, "refused malformed CSV row")

	for _, tc := range []struct {
		name string
		spec f4gImportRequest
	}{
		{"unsupported extension", f4gImportRequest{
			revision: f4gString("3"), fileName: "draft.xlsx",
			content: []byte(f1jCleanDraft),
		}},
		{"JSON not object", f4gImportRequest{
			revision: f4gString("3"), fileName: "draft.json",
			media: "application/json", content: []byte(`[]`),
		}},
		{"CSV empty", f4gImportRequest{
			revision: f4gString("3"), fileName: "draft.csv",
			media: "text/csv", content: nil,
		}},
		{"CSV header only", f4gImportRequest{
			revision: f4gString("3"), fileName: "draft.csv",
			media: "text/csv", content: []byte("box_01_std_sales\n"),
		}},
		{"CSV duplicate header", f4gImportRequest{
			revision: f4gString("3"), fileName: "draft.csv",
			media: "text/csv", content: []byte("box_01_std_sales,box_01_std_sales\n1.00,2.00\n"),
		}},
		{"CSV extra row", f4gImportRequest{
			revision: f4gString("3"), fileName: "draft.csv",
			media: "text/csv", content: []byte("box_01_std_sales\n1.00\n2.00\n"),
		}},
		{"CSV extra column", f4gImportRequest{
			revision: f4gString("3"), fileName: "draft.csv",
			media: "text/csv", content: []byte("box_01_std_sales\n1.00,2.00\n"),
		}},
		{"missing file part", f4gImportRequest{
			revision: f4gString("3"), omitFile: true,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			problem := f4gProblem(t, f4gImportDraft(t, handler, f1eOwner1(), ref, tc.spec),
				http.StatusUnprocessableEntity)
			if len(problem.Errors) != 1 {
				t.Fatalf("%s issues = %+v, want one", tc.name, problem.Errors)
			}
			f4gAssertUnchanged(t, st, before, tc.name)
		})
	}

	nonMultipart := f4gSendImport(t, handler, func() *auth.Principal {
		actor := f1eOwner1()
		return &actor
	}(), ref, []byte("{}"), "application/json")
	nonMultipartProblem := f4gProblem(t, nonMultipart, http.StatusUnprocessableEntity)
	f4gAssertIssue(t, nonMultipartProblem.Errors, "/file", "file_format")
	f4gAssertUnchanged(t, st, before, "non-multipart import")

	stale := f4gProblem(t, f4gImportDraft(t, handler, f1eOwner1(), ref,
		f4gImportRequest{
			revision: f4gString("2"), fileName: "draft.json",
			media: "application/json", content: []byte(f1jCleanDraft),
		}), http.StatusConflict)
	f4gAssertIssue(t, stale.Errors, "/revision", "stale_revision")
	f4gAssertUnchanged(t, st, before, "stale revision import")

	noRevision := f4gProblem(t, f4gImportDraft(t, handler, f1eOwner1(), ref,
		f4gImportRequest{
			fileName: "draft.json", media: "application/json",
			content: []byte(f1jCleanDraft),
		}), http.StatusUnprocessableEntity)
	f4gAssertIssue(t, noRevision.Errors, "/revision", "required")
	f4gAssertUnchanged(t, st, before, "missing revision import")

	badRevision := f4gProblem(t, f4gImportDraft(t, handler, f1eOwner1(), ref,
		f4gImportRequest{
			revision: f4gString("abc"), fileName: "draft.json",
			media: "application/json", content: []byte(f1jCleanDraft),
		}), http.StatusUnprocessableEntity)
	f4gAssertIssue(t, badRevision.Errors, "/revision", "wrong_type")

	zeroRevision := f4gProblem(t, f4gImportDraft(t, handler, f1eOwner1(), ref,
		f4gImportRequest{
			revision: f4gString("0"), fileName: "draft.json",
			media: "application/json", content: []byte(f1jCleanDraft),
		}), http.StatusUnprocessableEntity)
	f4gAssertIssue(t, zeroRevision.Errors, "/revision", "out_of_range")
	f4gAssertUnchanged(t, st, before, "invalid revision imports")

	f1iAssertProblem(t, f4gImportDraft(t, handler, f1eOwner2(), ref,
		f4gImportRequest{
			revision: f4gString("3"), fileName: "draft.json",
			media: "application/json", content: []byte(f1jCleanDraft),
		}), http.StatusNotFound, "", "")
	f1iAssertProblem(t, f4gImportDraft(t, handler, f1iCheckerB(), ref,
		f4gImportRequest{
			revision: f4gString("3"), fileName: "draft.json",
			media: "application/json", content: []byte(f1jCleanDraft),
		}), http.StatusNotFound, "", "")
	f4gAssertUnchanged(t, st, before, "foreign import callers")

	body, contentType := f4gMultipartBody(t, f4gImportRequest{
		revision: f4gString("3"), fileName: "draft.json",
		media: "application/json", content: []byte(f1jCleanDraft),
	})
	f1iAssertProblem(t, f4gSendImport(t, handler, nil, ref, body, contentType),
		http.StatusUnauthorized, "", "")
	wrongMethod := f1iRequest(t, handler, f1eOwner1(), http.MethodGet,
		f4gImportPath(ref), "")
	if wrongMethod.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET draft import status = %d, want 405", wrongMethod.Code)
	}
	f4gAssertUnchanged(t, st, before, "unauthorized and wrong-method imports")
}

func TestF4gRefusesFileAbovePackLimit(t *testing.T) {
	t.Parallel()
	base := f1iPack(t)
	pack := *base
	pack.Filing.Uploads.MaxBytes = int64(len(f4gCleanCSV))
	handler, st := f1iHandlerWithPack(t, &pack)
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-1", "2026-12-01", "2027-01-01", "open")
	opened := f1iOpenReturn(t, handler, "ob-1")
	before := f1iSnapshot(t, st)

	over := f4gProblem(t, f4gImportDraft(t, handler, f1eOwner1(), opened.Reference,
		f4gImportRequest{
			revision: f4gString("1"), fileName: "over.csv", media: "text/csv",
			content: []byte(f4gCleanCSV + "\n"),
		}), http.StatusUnprocessableEntity)
	if len(over.Errors) != 1 || over.Errors[0].Pointer != "/file" ||
		over.Errors[0].Reason != "file_too_large" || over.Errors[0].Detail == "" {
		t.Fatalf("oversized import issues = %+v, want /file file_too_large", over.Errors)
	}
	f4gAssertUnchanged(t, st, before, "oversized import")

	exact := f1iDecodeReturn(t, f4gImportDraft(t, handler, f1eOwner1(), opened.Reference,
		f4gImportRequest{
			revision: f4gString("1"), fileName: "exact.csv", media: "text/csv",
			content: []byte(f4gCleanCSV),
		}), http.StatusOK)
	if exact.Revision != 2 || len(exact.Fields) != 5 {
		t.Fatalf("exact-limit import view = %+v", exact)
	}
}

type f4gChannelResult struct {
	validation filing.ReturnValidation
	version    filing.ReturnVersionView
	assessment filing.AssessmentView
}

func TestF4gSameContentThroughAPIAndImportAndBulkHasSameDigestAndAssessment(t *testing.T) {
	t.Parallel()
	pack := f1iPack(t)
	st := openFilingTestStore(t)
	handler := filing.NewReturnHandler(st, pack, f1iClock(), f1oTestOptions()...)
	service := filing.NewReturnService(st, pack, f1iClock(), f1oTestOptions()...)
	refs := f4gSeedChannelReturns(t, st, handler)
	results := []f4gChannelResult{
		f4gAPIChannelResult(t, handler, refs[0]),
		f4gImportChannelResult(t, handler, refs[1], f4gImportRequest{
			revision: f4gString("1"), fileName: "draft.csv",
			media: "text/csv", content: []byte(f4gCleanCSV),
		}, "f4g-import"),
		f4gBulkChannelResult(t, handler, service, refs[2]),
	}
	f4gAssertChannelParity(t, results)
}

func f4gSeedChannelReturns(t *testing.T, st *store.Store, handler http.Handler) []string {
	t.Helper()
	f1iSeedRegistration(t, st, "typereg-1")
	periods := []string{"2026-09-01", "2026-10-01", "2026-11-01"}
	obligations := []string{"ob-api", "ob-import", "ob-bulk"}
	refs := make([]string, len(obligations))
	for i, obligation := range obligations {
		f1iSeedObligation(t, st, "typereg-1", obligation, periods[i], "2026-09-01", "open")
		refs[i] = f1iOpenReturn(t, handler, obligation).Reference
	}
	return refs
}

func f4gAPIChannelResult(t *testing.T, handler http.Handler, ref string) f4gChannelResult {
	t.Helper()
	saved := f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPut,
		f1iDraftPath(ref), f1iSaveBody(1, vatBaseline)), http.StatusOK)
	if saved.Revision != 2 {
		t.Fatalf("API saved revision = %d, want 2", saved.Revision)
	}
	validation := f4gValidateDraft(t, handler, ref)
	version := f1lDecodeVersion(t, f4gSubmit(t, handler, ref, "f4g-api"), http.StatusCreated)
	return f4gChannelResult{validation: validation, version: version,
		assessment: f4gAssessmentView(t, handler, ref, 1)}
}

func f4gImportChannelResult(t *testing.T, handler http.Handler, ref string,
	request f4gImportRequest, key string,
) f4gChannelResult {
	t.Helper()
	imported := f1iDecodeReturn(t, f4gImportDraft(t, handler, f1eOwner1(), ref, request),
		http.StatusOK)
	if imported.Revision != 2 {
		t.Fatalf("%s imported revision = %d, want 2", key, imported.Revision)
	}
	validation := f4gValidateDraft(t, handler, ref)
	version := f1lDecodeVersion(t, f4gSubmit(t, handler, ref, key), http.StatusCreated)
	return f4gChannelResult{validation: validation, version: version,
		assessment: f4gAssessmentView(t, handler, ref, 1)}
}

func f4gBulkChannelResult(t *testing.T, handler http.Handler, service *filing.ReturnService,
	ref string,
) f4gChannelResult {
	t.Helper()
	imported := f1iDecodeReturn(t, f4gImportDraft(t, handler, f1eOwner1(), ref,
		f4gImportRequest{
			revision: f4gString("1"), fileName: "draft.json",
			media: "application/json", content: []byte(f1jCleanDraft),
		}), http.StatusOK)
	if imported.Revision != 2 {
		t.Fatalf("bulk imported revision = %d, want 2", imported.Revision)
	}
	validation := f4gValidateDraft(t, handler, ref)
	version, err := service.SubmitOnChannel(t.Context(), f1eOwner1(), ref,
		countrypack.ReturnChannelBulk, filing.ReturnSubmissionInput{})
	if err != nil {
		t.Fatalf("bulk submit: %v", err)
	}
	if version.Channel != countrypack.ReturnChannelBulk ||
		version.State != filing.ReturnStateSubmitted {
		t.Fatalf("bulk version = %+v", version)
	}
	return f4gChannelResult{validation: validation, version: version,
		assessment: f4gAssessmentView(t, handler, ref, 1)}
}

func f4gValidateDraft(t *testing.T, handler http.Handler, ref string) filing.ReturnValidation {
	t.Helper()
	return f1jDecodeValidation(t, f1iRequest(t, handler, f1eOwner1(),
		http.MethodPost, f1jValidationPath(ref), ""))
}

func f4gAssertChannelParity(t *testing.T, results []f4gChannelResult) {
	t.Helper()
	if len(results) != 3 {
		t.Fatalf("channel results = %d, want 3", len(results))
	}
	if len(results[0].version.Digest) != 64 {
		t.Fatalf("digest = %q, want 64 hex characters", results[0].version.Digest)
	}
	for i, result := range results {
		f4gAssertChannelMatches(t, i+1, result, results[0])
	}
}

func f4gAssertChannelMatches(t *testing.T, index int, got, want f4gChannelResult) {
	t.Helper()
	if got.version.Digest != want.version.Digest {
		t.Fatalf("version %d digest = %s, want %s",
			index, got.version.Digest, want.version.Digest)
	}
	if !reflect.DeepEqual(got.validation, want.validation) ||
		len(got.validation.Issues) != 0 || len(got.validation.Warnings) != 0 {
		t.Fatalf("version %d validation = %+v, want clean %+v",
			index, got.validation, want.validation)
	}
	if got.assessment.Outcome != filing.AssessmentOutcomePassed ||
		got.assessment.AssessedTaxDue != "15000.00" ||
		got.assessment.DeclaredTaxDue != "15000.00" ||
		got.assessment.AssessedTaxDue != want.assessment.AssessedTaxDue {
		t.Fatalf("version %d assessment = %+v, want passed 15000.00", index, got.assessment)
	}
}

func f4gAssessmentView(t *testing.T, handler http.Handler, ref string,
	version int,
) filing.AssessmentView {
	t.Helper()
	rec := f1iRequest(t, handler, f1eOwner1(), http.MethodGet,
		"/api/v1/returns/"+ref+"/versions/"+jsonNumber(version)+"/assessment", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("assessment status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var view filing.AssessmentView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode assessment: %v; body=%s", err, rec.Body.String())
	}
	return view
}

func f4gSubmit(t *testing.T, handler http.Handler, ref, key string) *httptest.ResponseRecorder {
	t.Helper()
	return f1lSubmit(t, handler, f1eOwner1(), ref, `{}`, key)
}
