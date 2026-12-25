package filing_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type f2sRenderer struct {
	mu     sync.Mutex
	inputs []filing.ReceiptDocumentInput
	err    error
}

func (r *f2sRenderer) ReceiptPDF(input filing.ReceiptDocumentInput) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.inputs = append(r.inputs, input)
	if r.err != nil {
		return nil, r.err
	}
	return []byte(f2sExpectedPDF(input)), nil
}

func (r *f2sRenderer) recorded() []filing.ReceiptDocumentInput {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]filing.ReceiptDocumentInput(nil), r.inputs...)
}

func f2sExpectedPDF(input filing.ReceiptDocumentInput) string {
	return "PDF:[" + input.Reference + "][" + input.Kind + "][" + input.Serial +
		"][" + input.Credential + "][" + input.VerificationURL + "]"
}

type f2sFixture struct {
	returns  filing.ReturnVersionView
	receipt  filing.ReturnReceiptView
	handler  http.Handler
	renderer *f2sRenderer
	store    *store.Store
}

func newF2sFixture(t *testing.T) f2sFixture {
	t.Helper()
	return f2sSetup(t, true)
}

func newF2sFixtureWithoutRenderer(t *testing.T) f2sFixture {
	t.Helper()
	return f2sSetup(t, false)
}

func f2sSetup(t *testing.T, withRenderer bool) f2sFixture {
	t.Helper()
	pack := f1iPack(t)
	st := openFilingTestStore(t)
	renderer := &f2sRenderer{}
	opts := []filing.ReturnServiceOption{filing.WithReceiptSigner(f1oFakeSigner{})}
	if withRenderer {
		opts = append(opts, filing.WithReceiptDocumentRenderer(renderer))
	}
	returns := filing.NewReturnHandler(st, pack, f1iClock(), opts...)
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-1", "2026-12-01", "2027-01-01", "open")
	opened := f1lPrepareCleanDraft(t, returns)
	version := f1lDecodeVersion(t, f1lSubmit(t, returns, f1eOwner1(),
		opened.Reference, `{}`, "f2s-issue"), http.StatusCreated)
	if version.Receipt == nil {
		t.Fatal("submitted version has no receipt")
	}
	return f2sFixture{
		returns: version, receipt: *version.Receipt,
		handler: returns, renderer: renderer, store: st,
	}
}

func f2sRequest(t *testing.T, handler http.Handler, actor auth.Principal,
	method, target, accept string,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(auth.WithPrincipal(t.Context(), actor),
		method, target, http.NoBody)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func f2sExpectedInput(f f2sFixture) filing.ReceiptDocumentInput {
	return filing.ReceiptDocumentInput{
		Reference:  f.receipt.Reference,
		Kind:       f.receipt.Kind,
		Serial:     f.receipt.Serial,
		Credential: f.receipt.Credential,
		VerificationURL: "https://registry.example/api/v1/filing-receipts/" +
			f.receipt.Reference + "/verification",
	}
}

func f2sAssertPDFResponse(t *testing.T, rec *httptest.ResponseRecorder, want string) {
	t.Helper()
	if rec.Code != http.StatusOK || rec.Body.String() != want {
		t.Fatalf("document = %d %s, want 200 %s", rec.Code, rec.Body.String(), want)
	}
	if rec.Header().Get("Content-Type") != "application/pdf" ||
		rec.Header().Get("Content-Disposition") != `attachment; filename="filing-receipt.pdf"` ||
		rec.Header().Get("Cache-Control") != "no-store" ||
		rec.Header().Get("Vary") != "Accept" {
		t.Fatalf("document headers = %v", rec.Header())
	}
}

func TestF2sReceiptDocumentIsPDFFromStoredReceiptAndRepeatable(t *testing.T) {
	t.Parallel()
	f := newF2sFixture(t)
	before := f1lSnapshot(t, f.store)
	path := f1oReceiptPath(f.returns.Return, 1)
	want := f2sExpectedPDF(f2sExpectedInput(f))

	first := f2sRequest(t, f.handler, f1eOwner1(), http.MethodGet, path, "application/pdf")
	f2sAssertPDFResponse(t, first, want)
	second := f2sRequest(t, f.handler, f1eOwner1(), http.MethodGet, path, "application/pdf")
	f2sAssertPDFResponse(t, second, want)
	if first.Body.String() != second.Body.String() {
		t.Fatalf("second document = %q, want %q", second.Body.String(), first.Body.String())
	}
	recorded := f.renderer.recorded()
	if len(recorded) != 2 || !reflect.DeepEqual(recorded[0], f2sExpectedInput(f)) ||
		!reflect.DeepEqual(recorded[1], recorded[0]) {
		t.Fatalf("renderer input = %+v, want twice %+v", recorded, f2sExpectedInput(f))
	}
	if got := f1lSnapshot(t, f.store); got != before {
		t.Fatalf("reading the receipt document changed state: before=%s after=%s", before, got)
	}
}

func TestF2sReceiptDocumentComesFromStoredReceiptNotCurrentData(t *testing.T) {
	t.Parallel()
	f := newF2sFixture(t)
	path := f1oReceiptPath(f.returns.Return, 1)
	want := f2sExpectedPDF(f2sExpectedInput(f))
	changes := []struct {
		query string
		args  []any
	}{
		{`UPDATE return_version SET state = 'replaced', revision = revision + 1
		  WHERE "return" = $1 AND version_no = 1`, []any{f.returns.Return}},
		{`UPDATE registration_view SET taxpayer_reference = 'taxpayer-changed'`, nil},
		{`UPDATE obligation SET period_start = '2026-11-01' WHERE reference = 'ob-1'`, nil},
		{`UPDATE tax_return SET return_type = 'changed' WHERE reference = $1`, []any{f.returns.Return}},
	}
	for _, change := range changes {
		if _, err := f.store.Exec(t.Context(), change.query, change.args...); err != nil {
			t.Fatalf("change current data: %v", err)
		}
	}
	before := f1lSnapshot(t, f.store)
	rec := f2sRequest(t, f.handler, f1eOwner1(), http.MethodGet, path, "application/pdf")
	f2sAssertPDFResponse(t, rec, want)
	if recorded := f.renderer.recorded(); len(recorded) != 1 ||
		!reflect.DeepEqual(recorded[0], f2sExpectedInput(f)) {
		t.Fatalf("renderer input = %+v, want stored receipt only %+v", recorded, f2sExpectedInput(f))
	}
	if got := f1lSnapshot(t, f.store); got != before {
		t.Fatalf("document read changed state: before=%s after=%s", before, got)
	}
}

func TestF2sReceiptNegotiatesPDFOnlyWhenAccepted(t *testing.T) {
	t.Parallel()
	f := newF2sFixture(t)
	path := f1oReceiptPath(f.returns.Return, 1)
	wantPDF := f2sExpectedPDF(f2sExpectedInput(f))
	cases := []struct {
		accept      string
		contentType string
		pdf         bool
	}{
		{"", "application/json", false},
		{"application/json", "application/json", false},
		{"image/png", "application/json", false},
		{"application/pdf; bad parameter", "application/json", false},
		{"application/pdf;q=0", "application/json", false},
		{"application/pdf", "application/pdf", true},
		{"text/html, application/pdf;q=0.8", "application/pdf", true},
	}
	for _, tc := range cases {
		rec := f2sRequest(t, f.handler, f1eOwner1(), http.MethodGet, path, tc.accept)
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != tc.contentType {
			t.Fatalf("Accept %q = %d %q, want 200 %q", tc.accept, rec.Code,
				rec.Header().Get("Content-Type"), tc.contentType)
		}
		if tc.pdf {
			f2sAssertPDFResponse(t, rec, wantPDF)
			continue
		}
		if rec.Header().Get("Vary") != "Accept" {
			t.Fatalf("Accept %q Vary = %q, want Accept", tc.accept, rec.Header().Get("Vary"))
		}
		var view filing.ReturnReceiptView
		if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil || !reflect.DeepEqual(view, f.receipt) {
			t.Fatalf("Accept %q receipt = %+v (%v), want %+v", tc.accept, view, err, f.receipt)
		}
	}
	if recorded := f.renderer.recorded(); len(recorded) != 2 {
		t.Fatalf("renderer calls = %d, want 2 PDF requests", len(recorded))
	}
}

func TestF2sReceiptDocumentRefusalsLeaveStoredStateUnchanged(t *testing.T) {
	t.Parallel()
	f := newF2sFixture(t)
	path := f1oReceiptPath(f.returns.Return, 1)
	before := f1lSnapshot(t, f.store)
	refusals := []struct {
		name   string
		actor  auth.Principal
		method string
		target string
		status int
		allow  string
	}{
		{"other applicant", f1eOwner2(), http.MethodGet, path, http.StatusNotFound, ""},
		{"missing version", f1eOwner1(), http.MethodGet,
			f1oReceiptPath(f.returns.Return, 2), http.StatusNotFound, ""},
		{"unknown return", f1eOwner1(), http.MethodGet,
			f1oReceiptPath("return-missing", 1), http.StatusNotFound, ""},
		{"zero version", f1eOwner1(), http.MethodGet,
			f1lVersionPath(f.returns.Return, 0) + "/receipt", http.StatusNotFound, ""},
		{"text version", f1eOwner1(), http.MethodGet,
			f1lVersionsPath(f.returns.Return) + "/abc/receipt", http.StatusNotFound, ""},
		{"wrong method", f1eOwner1(), http.MethodPost, path, http.StatusMethodNotAllowed, http.MethodGet},
	}
	for _, tc := range refusals {
		rec := f2sRequest(t, f.handler, tc.actor, tc.method, tc.target, "application/pdf")
		f1iAssertProblem(t, rec, tc.status, "", "")
		if tc.allow != "" && rec.Header().Get("Allow") != tc.allow {
			t.Fatalf("%s Allow = %q, want %q", tc.name, rec.Header().Get("Allow"), tc.allow)
		}
		if got := f1lSnapshot(t, f.store); got != before {
			t.Fatalf("%s changed stored state: before=%s after=%s", tc.name, before, got)
		}
	}
	if recorded := f.renderer.recorded(); len(recorded) != 0 {
		t.Fatalf("refused requests reached the renderer: %+v", recorded)
	}

	noPrincipal := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, http.NoBody)
	noPrincipal.Header.Set("Accept", "application/pdf")
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, noPrincipal)
	f1iAssertProblem(t, rec, http.StatusUnauthorized, "", "")
	if got := f1lSnapshot(t, f.store); got != before {
		t.Fatalf("anonymous document request changed state: before=%s after=%s", before, got)
	}

	if _, err := f.store.Exec(t.Context(),
		`UPDATE registration_view SET view_state = 'bootstrapping'
		 WHERE registration_reference = 'typereg-1'`); err != nil {
		t.Fatalf("mark view bootstrapping: %v", err)
	}
	before = f1lSnapshot(t, f.store)
	bootstrapping := f2sRequest(t, f.handler, f1eOwner1(), http.MethodGet, path, "application/pdf")
	f1iAssertProblem(t, bootstrapping, http.StatusConflict,
		"/registration_reference", "registration_view_not_ready")
	if got := f1lSnapshot(t, f.store); got != before {
		t.Fatalf("bootstrapping refusal changed state: before=%s after=%s", before, got)
	}
}

func TestF2sReceiptDocumentRendererFailuresReturnServerError(t *testing.T) {
	t.Parallel()
	f := newF2sFixture(t)
	path := f1oReceiptPath(f.returns.Return, 1)
	before := f1lSnapshot(t, f.store)
	f.renderer.err = errors.New("renderer unavailable")
	failed := f2sRequest(t, f.handler, f1eOwner1(), http.MethodGet, path, "application/pdf")
	f1iAssertProblem(t, failed, http.StatusInternalServerError, "", "")
	if strings.Contains(failed.Body.String(), "renderer unavailable") {
		t.Fatalf("document failure disclosed internal error: %s", failed.Body)
	}
	if got := f1lSnapshot(t, f.store); got != before {
		t.Fatalf("failed rendering changed state: before=%s after=%s", before, got)
	}

	without := newF2sFixtureWithoutRenderer(t)
	before = f1lSnapshot(t, without.store)
	missing := f2sRequest(t, without.handler, f1eOwner1(), http.MethodGet,
		f1oReceiptPath(without.returns.Return, 1), "application/pdf")
	f1iAssertProblem(t, missing, http.StatusInternalServerError, "", "")
	if got := f1lSnapshot(t, without.store); got != before {
		t.Fatalf("missing renderer changed state: before=%s after=%s", before, got)
	}
}
