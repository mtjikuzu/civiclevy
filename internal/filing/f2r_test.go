package filing_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type f2rFixture struct {
	returns filing.ReturnVersionView
	receipt filing.ReturnReceiptView
	handler http.Handler
	store   *store.Store
}

func newF2rFixture(t *testing.T) f2rFixture {
	t.Helper()
	pack := f1iPack(t)
	st := openFilingTestStore(t)
	returns := filing.NewReturnHandler(st, pack, f1iClock(), f1oTestOptions()...)
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-1", "2026-12-01", "2027-01-01", "open")
	opened := f1lPrepareCleanDraft(t, returns)
	version := f1lDecodeVersion(t, f1lSubmit(t, returns, f1eOwner1(),
		opened.Reference, `{}`, "f2r-issue"), http.StatusCreated)
	if version.Receipt == nil {
		t.Fatal("submitted version has no receipt")
	}
	return f2rFixture{
		returns: version,
		receipt: *version.Receipt,
		handler: filing.NewReceiptVerificationHandler(st, pack, f1iClock()),
		store:   st,
	}
}

func f2rPath(reference string) string {
	return "/api/v1/filing-receipts/" + reference + "/verification"
}

func f2rVerify(t *testing.T, handler http.Handler, method, remote, reference string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, f2rPath(reference), http.NoBody)
	if remote != "" {
		req.RemoteAddr = remote
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func f2rDecode(t *testing.T, rec *httptest.ResponseRecorder) filing.ReceiptVerificationView {
	t.Helper()
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/json" ||
		rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("verification = %d %q %q; body=%s", rec.Code,
			rec.Header().Get("Content-Type"), rec.Header().Get("Cache-Control"), rec.Body.String())
	}
	var view filing.ReceiptVerificationView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode verification: %v; body=%s", err, rec.Body.String())
	}
	return view
}

func f2rAssertValidFacts(t *testing.T, f f2rFixture, view filing.ReceiptVerificationView,
	wantStatus string,
) {
	t.Helper()
	want := filing.ReceiptVerificationView{
		Reference:         f.receipt.Reference,
		Status:            wantStatus,
		TaxpayerReference: "taxpayer-000000001",
		ReturnType:        "vat_monthly",
		PeriodStart:       "2026-12-01",
		PeriodEnd:         "2027-01-01",
		Version:           1,
		Digest:            f.returns.Digest,
		FiledAt:           f.returns.FiledAt,
		FiledOn:           "2027-01-05",
	}
	if !reflect.DeepEqual(view, want) {
		t.Fatalf("verification = %+v, want %+v", view, want)
	}
}

func TestF2rValidReceiptVerifiesAnonymouslyWithOnlySignedFacts(t *testing.T) {
	t.Parallel()
	f := newF2rFixture(t)
	before := f1lSnapshot(t, f.store)

	view := f2rDecode(t, f2rVerify(t, f.handler, http.MethodGet, "", f.receipt.Reference))
	f2rAssertValidFacts(t, f, view, filing.ReceiptStatusValid)

	body := f2rVerify(t, f.handler, http.MethodGet, "", f.receipt.Reference).Body.String()
	var raw map[string]any
	if err := json.Unmarshal([]byte(body), &raw); err != nil {
		t.Fatalf("decode raw verification: %v", err)
	}
	wantKeys := []string{
		"reference", "status", "taxpayer_reference", "return_type", "period_start",
		"period_end", "version", "digest", "filed_at", "filed_on",
	}
	if len(raw) != len(wantKeys) {
		t.Fatalf("verification keys = %v, want exactly %v", raw, wantKeys)
	}
	for _, key := range wantKeys {
		if _, ok := raw[key]; !ok {
			t.Fatalf("verification is missing %q: %s", key, body)
		}
	}
	for _, forbidden := range []string{"15000", "250000", "box_", "credential", "serial",
		"principal-owner", "Example"} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("public verification disclosed %q: %s", forbidden, body)
		}
	}

	method := f2rVerify(t, f.handler, http.MethodPost, "", f.receipt.Reference)
	f1iAssertProblem(t, method, http.StatusMethodNotAllowed, "", "")
	if method.Header().Get("Allow") != http.MethodGet ||
		method.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("method refusal headers = %v", method.Header())
	}
	if got := f1lSnapshot(t, f.store); got != before {
		t.Fatalf("public verification changed stored state: before=%s after=%s", before, got)
	}
}

func TestF2rRevokedReceiptStatusFollowsVersionAndReceiptRevocation(t *testing.T) {
	t.Parallel()
	f := newF2rFixture(t)
	setVersionState := func(state string) {
		t.Helper()
		if _, err := f.store.Exec(t.Context(),
			`UPDATE return_version SET state = $2, revision = revision + 1
			 WHERE "return" = $1 AND version_no = 1`, f.returns.Return, state); err != nil {
			t.Fatalf("set version state %s: %v", state, err)
		}
	}
	verifyStatus := func(want string) {
		t.Helper()
		before := f1lSnapshot(t, f.store)
		view := f2rDecode(t, f2rVerify(t, f.handler, http.MethodGet, "", f.receipt.Reference))
		f2rAssertValidFacts(t, f, view, want)
		if got := f1lSnapshot(t, f.store); got != before {
			t.Fatalf("verification changed stored state: before=%s after=%s", before, got)
		}
	}

	for _, state := range []string{"rejected", "withdrawn"} {
		setVersionState(state)
		verifyStatus(filing.ReceiptStatusRevoked)
	}
	setVersionState(filing.ReturnStateSubmitted)
	verifyStatus(filing.ReceiptStatusValid)

	if _, err := f.store.Exec(t.Context(),
		`UPDATE filing_receipt SET revoked_at = issued_at WHERE reference = $1`,
		f.receipt.Reference); err != nil {
		t.Fatalf("revoke receipt for cancelled version: %v", err)
	}
	verifyStatus(filing.ReceiptStatusRevoked)

	if _, err := f.store.Exec(t.Context(),
		`UPDATE filing_receipt SET revoked_at = issued_at + interval '1 second'
		 WHERE reference = $1`, f.receipt.Reference); err == nil {
		t.Fatal("second receipt revocation succeeded, want append-only refusal")
	}
	if _, err := f.store.Exec(t.Context(),
		`UPDATE filing_receipt SET credential = 'changed' WHERE reference = $1`,
		f.receipt.Reference); err == nil {
		t.Fatal("receipt credential update succeeded, want append-only refusal")
	}
	if _, err := f.store.Exec(t.Context(),
		`DELETE FROM filing_receipt WHERE reference = $1`, f.receipt.Reference); err == nil {
		t.Fatal("receipt delete succeeded, want append-only refusal")
	}
	if got := f2rDecode(t, f2rVerify(t, f.handler, http.MethodGet, "", f.receipt.Reference)).
		Status; got != filing.ReceiptStatusRevoked {
		t.Fatalf("receipt status after refused mutations = %q, want revoked", got)
	}
}

func TestF2rUnknownAndMalformedReceiptsShareNotFound(t *testing.T) {
	t.Parallel()
	f := newF2rFixture(t)
	before := f1lSnapshot(t, f.store)
	refs := []string{"receipt-999999", "not-a-receipt", "receipt-00001", "receipt-ABCDEF"}
	var first string
	for index, ref := range refs {
		rec := f2rVerify(t, f.handler, http.MethodGet, "", ref)
		f1iAssertProblem(t, rec, http.StatusNotFound, "", "")
		if rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s Cache-Control = %q, want no-store", ref, rec.Header().Get("Cache-Control"))
		}
		body := rec.Body.String()
		if strings.Contains(body, ref) {
			t.Fatalf("not-found response echoed reference %q: %s", ref, body)
		}
		if index == 0 {
			first = body
		} else if body != first {
			t.Fatalf("malformed reference %q body = %s, want same as unknown %s", ref, body, first)
		}
		var problem api.Problem
		if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil || problem.Detail == "" {
			t.Fatalf("decode not-found problem for %q: %+v %v", ref, problem, err)
		}
	}
	if got := f1lSnapshot(t, f.store); got != before {
		t.Fatalf("refused verifications changed stored state: before=%s after=%s", before, got)
	}
}

func TestF2rPublicVerificationAppliesRegistryLimits(t *testing.T) {
	t.Parallel()
	pack := f1iPack(t)
	pack.PublicLookup.PerClientPerMinute = 2
	pack.PublicLookup.OverallPerMinute = 3
	st := openFilingTestStore(t)
	handler := filing.NewReceiptVerificationHandler(st, pack, f1iClock())
	before := f1lSnapshot(t, st)

	const clientA = "192.0.2.10:1234"
	unknown := f2rVerify(t, handler, http.MethodGet, clientA, "receipt-999999")
	f1iAssertProblem(t, unknown, http.StatusNotFound, "", "")
	malformed := f2rVerify(t, handler, http.MethodGet, clientA, "receipt-00001")
	f1iAssertProblem(t, malformed, http.StatusNotFound, "", "")
	if unknown.Body.String() != malformed.Body.String() {
		t.Fatalf("unknown body %s differs from malformed %s", unknown.Body, malformed.Body)
	}
	limited := f2rVerify(t, handler, http.MethodGet, clientA, "receipt-00002")
	f1iAssertProblem(t, limited, http.StatusTooManyRequests, "", "")
	if limited.Header().Get("Retry-After") != "60" ||
		limited.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("limited headers = %v, want Retry-After 60 and no-store", limited.Header())
	}
	if strings.Contains(limited.Body.String(), "receipt-00002") {
		t.Fatalf("limited reply echoed reference: %s", limited.Body)
	}

	otherClient := f2rVerify(t, handler, http.MethodGet, "192.0.2.11:4321", "receipt-00003")
	f1iAssertProblem(t, otherClient, http.StatusNotFound, "", "")
	overall := f2rVerify(t, handler, http.MethodGet, "192.0.2.12:5678", "receipt-00003")
	f1iAssertProblem(t, overall, http.StatusTooManyRequests, "", "")
	if overall.Header().Get("Retry-After") != "60" {
		t.Fatalf("overall Retry-After = %q, want 60", overall.Header().Get("Retry-After"))
	}
	if got := f1lSnapshot(t, st); got != before {
		t.Fatalf("limited verifications changed stored state: before=%s after=%s", before, got)
	}
}
