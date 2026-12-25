package paper

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/filing/canon"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

const f7bStampDate = "2027-01-19"

var f7bInstant = time.Date(2027, 1, 19, 9, 0, 0, 0, time.UTC)

type f7bClock struct {
	at time.Time
}

func (c *f7bClock) Now() time.Time { return c.at }

type f7bEnv struct {
	handler http.Handler
	st      *store.Store
	pack    *countrypack.Pack
	clock   *f7bClock
}

type f7bFakeSigner struct{}

func (f7bFakeSigner) SignReceipt(in filing.ReceiptSigningInput) (filing.SignedReceipt, error) {
	if in.Kind != filing.ReceiptKindFactOfFiling || in.Version != 1 || in.Digest == "" ||
		in.FiledOn == "" || in.IssuanceKey == "" {
		return filing.SignedReceipt{}, errors.New("incomplete signing input")
	}
	serial := "CLFACTOF-" + strings.NewReplacer(":", "-", "/", "-").Replace(in.IssuanceKey)
	credential := fmt.Sprintf("signed:%s:%s:%d:%s:%s:%s:%s",
		in.Digest, in.FiledOn, in.Version, in.Taxpayer, in.ReturnType,
		in.PeriodStart, in.PeriodEnd)
	return filing.SignedReceipt{Serial: serial, Credential: credential}, nil
}

type f7bFailSigner struct{}

func (f7bFailSigner) SignReceipt(filing.ReceiptSigningInput) (filing.SignedReceipt, error) {
	return filing.SignedReceipt{}, errors.New("signer unavailable")
}

type f7bEmptySigner struct{}

func (f7bEmptySigner) SignReceipt(filing.ReceiptSigningInput) (filing.SignedReceipt, error) {
	return filing.SignedReceipt{}, nil
}

func f7bPack(t *testing.T) *countrypack.Pack {
	t.Helper()
	pack, err := countrypack.Default(clock.NewFixedClock(f7bInstant))
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	return pack
}

func newF7bEnv(t *testing.T, pack *countrypack.Pack,
	opts ...ServiceOption,
) *f7bEnv {
	t.Helper()
	if pack == nil {
		pack = f7bPack(t)
	}
	st := openF7bStore(t)
	c := &f7bClock{at: f7bInstant}
	if len(opts) == 0 {
		opts = []ServiceOption{WithReceiptSigner(f7bFakeSigner{})}
	}
	handler := NewHandler(st, pack, c, opts...)
	return &f7bEnv{handler: handler, st: st, pack: pack, clock: c}
}

func openF7bStore(t *testing.T) *store.Store {
	t.Helper()
	base := storetest.MigratedURL(t)
	registry, err := store.New(t.Context(), base)
	if err != nil {
		t.Fatalf("open registry store: %v", err)
	}
	t.Cleanup(registry.Close)
	if err := registry.Init(t.Context()); err != nil {
		t.Fatalf("apply registry migrations: %v", err)
	}
	st, err := store.New(t.Context(), base,
		store.WithSchema(filing.Schema),
		store.WithRuntimeRole(filing.RuntimeRole),
		store.WithVersionTable(filing.VersionTable),
		store.WithMigrations(filing.Migrations()),
		store.WithFilingSchemaBootstrap(),
	)
	if err != nil {
		t.Fatalf("open filing store: %v", err)
	}
	t.Cleanup(st.Close)
	if err := st.Init(t.Context()); err != nil {
		t.Fatalf("apply filing migrations: %v", err)
	}
	return st
}

func f7bValidTIN(t *testing.T, pack *countrypack.Pack) string {
	t.Helper()
	for serial := int64(1); serial < 1000; serial++ {
		tin, skipped, err := pack.TINRule().Issue(serial)
		if err != nil {
			t.Fatalf("issue TIN for serial %d: %v", serial, err)
		}
		if !skipped && tin != "" {
			return tin
		}
	}
	t.Fatal("no issuable TIN below 1000")
	return ""
}

func f7bSeedRegistration(t *testing.T, st *store.Store, ref, tin, owner, office, segment string) {
	t.Helper()
	_, err := st.Exec(t.Context(),
		`INSERT INTO registration_view
		 (registration_reference, taxpayer_reference, tin, tax_type, office, segment,
		  owner_principal, parent_state, state, effective_start, frequency,
		  fiscal_year_end, view_state, revision)
		 VALUES ($1, $2, $3, 'vat', $4, $5, $6, 'active', 'active', '2026-12-15',
		         'monthly', '12-31', $7, 1)`,
		ref, "taxpayer-"+tin, tin, office, segment, owner, filing.ViewReady)
	if err != nil {
		t.Fatalf("insert registration view %s: %v", ref, err)
	}
}

func f7bSeedObligation(t *testing.T, st *store.Store, ref, reg, periodStart, opensOn, state string) {
	t.Helper()
	start, err := time.Parse(time.DateOnly, periodStart)
	if err != nil {
		t.Fatalf("parse period start %q: %v", periodStart, err)
	}
	periodEnd := start.AddDate(0, 1, 0).Format(time.DateOnly)
	_, err = st.Exec(t.Context(),
		`INSERT INTO obligation
		 (reference, registration_reference, return_type, period_start, period_end,
		  opens_on, statutory_due_date, effective_due_date, state, revision)
		 VALUES ($1, $2, 'vat_monthly', $3, $4, $5, '2027-02-20', '2027-02-20', $6, 1)`,
		ref, reg, periodStart, periodEnd, opensOn, state)
	if err != nil {
		t.Fatalf("insert obligation %s: %v", ref, err)
	}
}

func f7bSeedOpen(t *testing.T, env *f7bEnv, tin string) {
	t.Helper()
	f7bSeedRegistration(t, env.st, "typereg-1", tin, "principal-owner", "A", "small")
	f7bSeedObligation(t, env.st, "ob-1", "typereg-1", "2026-12-01", "2027-01-01", "open")
}

func f7bIntake(segments ...string) auth.Principal {
	if len(segments) == 0 {
		segments = []string{"small"}
	}
	return auth.Principal{
		ID:       "principal-intake-a",
		Roles:    []auth.Role{auth.Role(RoleIntakeOfficer)},
		Office:   "A",
		Offices:  []auth.Office{"A"},
		Segments: segments,
	}
}

func f7bIntakeOfficeB() auth.Principal {
	return auth.Principal{
		ID:       "principal-intake-b",
		Roles:    []auth.Role{auth.Role(RoleIntakeOfficer)},
		Office:   "B",
		Offices:  []auth.Office{"B"},
		Segments: []string{"small"},
	}
}

func f7bIntakeUnassigned() auth.Principal {
	return auth.Principal{
		ID:       "principal-intake-unassigned",
		Roles:    []auth.Role{auth.Role(RoleIntakeOfficer)},
		Office:   "C",
		Offices:  []auth.Office{"A"},
		Segments: []string{"small"},
	}
}

func f7bApplicant() auth.Principal {
	return auth.Principal{ID: "principal-owner", Roles: []auth.Role{auth.RoleApplicant}}
}

func f7bChecker() auth.Principal {
	return auth.Principal{
		ID:       "principal-checker-a",
		Roles:    []auth.Role{auth.RoleChecker},
		Office:   "A",
		Offices:  []auth.Office{"A"},
		Segments: []string{"small"},
	}
}

func f7bBody(t *testing.T, tin, returnType, periodStart, stampDate, office string) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"tin": tin, "return_type": returnType, "period_start": periodStart,
		"stamp_date": stampDate, "office": office,
	})
	if err != nil {
		t.Fatalf("encode paper receipt body: %v", err)
	}
	return string(body)
}

func f7bValidBody(t *testing.T, tin string) string {
	t.Helper()
	return f7bBody(t, tin, "vat_monthly", "2026-12-01", f7bStampDate, "A")
}

func f7bPost(t *testing.T, handler http.Handler, actor auth.Principal,
	body, key string,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(auth.WithPrincipal(t.Context(), actor),
		http.MethodPost, PaperReceiptsPath, strings.NewReader(body))
	if body == "" {
		req.Body = http.NoBody
	}
	if key != "" {
		req.Header.Set(idempotency.HeaderKey, key)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func f7bPostNoPrincipal(t *testing.T, handler http.Handler, body, key string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
		PaperReceiptsPath, strings.NewReader(body))
	if key != "" {
		req.Header.Set(idempotency.HeaderKey, key)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func f7bGet(t *testing.T, handler http.Handler, actor auth.Principal,
	method, ref string,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(auth.WithPrincipal(t.Context(), actor),
		method, "/api/v1/paper-documents/"+ref, http.NoBody)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func f7bGetNoPrincipal(t *testing.T, handler http.Handler, ref string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet,
		"/api/v1/paper-documents/"+ref, http.NoBody)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func f7bRequest(t *testing.T, handler http.Handler, actor auth.Principal,
	method, path string,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(auth.WithPrincipal(t.Context(), actor),
		method, path, http.NoBody)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func f7bDecodeDocument(t *testing.T, rec *httptest.ResponseRecorder, want int) DocumentView {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, want, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", got)
	}
	var view DocumentView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode paper document: %v; body=%s", err, rec.Body.String())
	}
	return view
}

func f7bAssertProblem(t *testing.T, rec *httptest.ResponseRecorder,
	want int, pointer, reason string,
) {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, want, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != api.ProblemMediaType {
		t.Fatalf("Content-Type = %q, want %q", got, api.ProblemMediaType)
	}
	var problem api.Problem
	if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil {
		t.Fatalf("decode problem: %v; body=%s", err, rec.Body.String())
	}
	if problem.Status != want || problem.Title == "" || problem.Detail == "" {
		t.Fatalf("problem = %+v, want status %d with title and detail", problem, want)
	}
	if pointer == "" {
		return
	}
	for _, issue := range problem.Errors {
		if issue.Pointer == pointer && issue.Reason == reason && issue.Detail != "" {
			return
		}
	}
	t.Fatalf("problem errors = %+v, want %s %s with detail", problem.Errors, pointer, reason)
}

func f7bSnapshot(t *testing.T, st *store.Store) string {
	t.Helper()
	var snapshot string
	if err := st.QueryRow(t.Context(),
		`SELECT
		   COALESCE((SELECT string_agg(to_jsonb(d)::text, ',' ORDER BY d.reference)
		             FROM paper_document d), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(r)::text, ',' ORDER BY r.reference)
		             FROM filing_receipt r), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(o)::text, ',' ORDER BY o.reference)
		             FROM obligation o), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(oh)::text, ',' ORDER BY oh.id)
		             FROM obligation_history oh), '') || '|' ||
		   COALESCE((SELECT string_agg(event_id || ':' || event_type, ',' ORDER BY event_id)
		             FROM outbox), '') || '|' ||
		   COALESCE((SELECT last_value::text || ':' || is_called::text
		             FROM filing_receipt_reference_seq), '')`).Scan(&snapshot); err != nil {
		t.Fatalf("read F7b snapshot: %v", err)
	}
	return snapshot
}

func TestF7bRecordsCounterReceiptAndFilesObligation(t *testing.T) {
	t.Parallel()
	env := newF7bEnv(t, nil)
	tin := f7bValidTIN(t, env.pack)
	f7bSeedOpen(t, env, tin)

	rec := f7bPost(t, env.handler, f7bIntake(), f7bValidBody(t, tin), "f7b-accept")
	view := f7bDecodeDocument(t, rec, http.StatusCreated)
	f7bAssertCreatedView(t, view, tin)
	f7bAssertReadBack(t, env, view)
	f7bAssertStoredReceipt(t, env, view)
	f7bAssertFiledObligation(t, env, view)
	f7bAssertReceiptEvent(t, env, view)
}

func f7bAssertCreatedView(t *testing.T, view DocumentView, tin string) {
	t.Helper()
	if !strings.HasPrefix(view.Reference, "paper-") ||
		view.RegistrationReference != "typereg-1" || view.ReturnType != "vat_monthly" ||
		view.Obligation != "ob-1" || view.StampDate != f7bStampDate ||
		view.Office != "A" || view.CaptureMode != "double" ||
		view.State != DocumentStateReceived || view.Batch != "" ||
		view.BarcodeToken != "" || view.ReceivedBy != "principal-intake-a" ||
		view.ResultingReturn != "" || view.ResultingVersion != 0 || view.Revision != 1 {
		t.Fatalf("paper document = %+v", view)
	}
	receipt := view.Receipt
	if receipt.Reference != "receipt-000001" || receipt.Kind != filing.ReceiptKindFactOfFiling ||
		!strings.HasPrefix(receipt.Serial, "CLFACTOF-") ||
		receipt.Digest != f7bExpectedDigest(t, view, tin) ||
		!receipt.FiledAt.Equal(f7bInstant) || receipt.FiledOn != f7bStampDate ||
		!receipt.IssuedAt.Equal(f7bInstant) ||
		receipt.CredentialReference != "cred-"+receipt.Serial ||
		receipt.Credential != fmt.Sprintf("signed:%s:%s:1:taxpayer-%s:vat_monthly:"+
			"2026-12-01:2027-01-01", receipt.Digest, receipt.FiledOn, tin) ||
		receipt.PrintCount != 0 || receipt.RevokedAt != nil {
		t.Fatalf("paper receipt = %+v", receipt)
	}
}

func f7bExpectedDigest(t *testing.T, view DocumentView, tin string) string {
	t.Helper()
	digest, err := canon.Digest(map[string]any{
		"document": view.Reference, "obligation": view.Obligation,
		"registration_reference": view.RegistrationReference,
		"taxpayer_reference":     "taxpayer-" + tin, "return_type": view.ReturnType,
		"period_start": "2026-12-01", "period_end": "2027-01-01",
		"stamp_date": view.StampDate, "office": view.Office,
		"received_by": view.ReceivedBy,
	})
	if err != nil {
		t.Fatalf("digest expected paper document: %v", err)
	}
	return digest
}

func f7bAssertReadBack(t *testing.T, env *f7bEnv, view DocumentView) {
	t.Helper()
	read := f7bDecodeDocument(t, f7bGet(t, env.handler, f7bIntake(),
		http.MethodGet, view.Reference), http.StatusOK)
	if read.Reference != view.Reference || !reflect.DeepEqual(read.Receipt, view.Receipt) ||
		read.State != view.State || read.Obligation != view.Obligation ||
		read.StampDate != view.StampDate || read.ReceivedBy != view.ReceivedBy {
		t.Fatalf("read document = %+v, want %+v", read, view)
	}
}

func f7bAssertStoredReceipt(t *testing.T, env *f7bEnv, view DocumentView) {
	t.Helper()
	var docs, receipts, kindRows int
	var documentReceipt, receiptKind string
	var returnNull, versionNull bool
	if err := env.st.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM paper_document),
		(SELECT count(*) FROM filing_receipt),
		(SELECT count(*) FROM filing_receipt WHERE kind = 'fact_of_filing'
		 AND "return" IS NULL AND version_no IS NULL),
		(SELECT receipt FROM paper_document WHERE reference = $1)`,
		view.Reference).Scan(&docs, &receipts, &kindRows, &documentReceipt); err != nil {
		t.Fatalf("read stored paper rows: %v", err)
	}
	if err := env.st.QueryRow(t.Context(),
		`SELECT kind, "return" IS NULL, version_no IS NULL
		 FROM filing_receipt WHERE reference = $1`, view.Receipt.Reference).
		Scan(&receiptKind, &returnNull, &versionNull); err != nil {
		t.Fatalf("read stored receipt: %v", err)
	}
	if docs != 1 || receipts != 1 || kindRows != 1 || documentReceipt != view.Receipt.Reference ||
		receiptKind != filing.ReceiptKindFactOfFiling || !returnNull || !versionNull {
		t.Fatalf("stored rows = docs %d receipts %d fact %d docReceipt %q kind %q null %v/%v",
			docs, receipts, kindRows, documentReceipt, receiptKind, returnNull, versionNull)
	}
}

func f7bAssertFiledObligation(t *testing.T, env *f7bEnv, view DocumentView) {
	t.Helper()
	var state, filedReturn, firstFiledOn string
	var revision int
	if err := env.st.QueryRow(t.Context(),
		`SELECT state, filed_return, first_filed_on, revision FROM obligation WHERE reference = 'ob-1'`).
		Scan(&state, &filedReturn, &firstFiledOn, &revision); err != nil {
		t.Fatalf("read obligation: %v", err)
	}
	if state != "filed" || filedReturn != "" || firstFiledOn != f7bStampDate || revision != 2 {
		t.Fatalf("obligation = %s/%s/%s rev %d, want filed on stamp date with empty return",
			state, filedReturn, firstFiledOn, revision)
	}
	var fromState, toState, cause, source, actor string
	if err := env.st.QueryRow(t.Context(),
		`SELECT from_state, to_state, cause, source_event, actor
		 FROM obligation_history WHERE obligation = 'ob-1'`).
		Scan(&fromState, &toState, &cause, &source, &actor); err != nil {
		t.Fatalf("read obligation history: %v", err)
	}
	if fromState != filing.ObligationOpen || toState != "filed" || cause != "filed" ||
		source != view.Reference || actor != "principal-intake-a" {
		t.Fatalf("obligation history = %s->%s %s %s %s", fromState, toState, cause, source, actor)
	}
}

func f7bAssertReceiptEvent(t *testing.T, env *f7bEnv, view DocumentView) {
	t.Helper()
	var eventType, subject string
	var revision, sequence int
	var raw []byte
	if err := env.st.QueryRow(t.Context(),
		`SELECT event_type, subject, revision, sequence, data FROM outbox`).
		Scan(&eventType, &subject, &revision, &sequence, &raw); err != nil {
		t.Fatalf("read outbox event: %v", err)
	}
	if eventType != filing.EventType(filing.ActionFilingFactOfFilingReceipt) ||
		subject != "typereg-1" || revision != 1 || sequence != 1 {
		t.Fatalf("outbox event = %s %s rev %d seq %d", eventType, subject, revision, sequence)
	}
	var payload filing.FactOfFilingReceiptPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode receipt event: %v", err)
	}
	if payload.Document != view.Reference || payload.Receipt != view.Receipt.Reference ||
		payload.Obligation != "ob-1" || payload.RegistrationReference != "typereg-1" ||
		payload.ReturnType != "vat_monthly" || payload.PeriodStart != "2026-12-01" ||
		payload.PeriodEnd != "2027-01-01" || payload.StampDate != f7bStampDate ||
		payload.Office != "A" || payload.Serial != view.Receipt.Serial ||
		payload.Digest != view.Receipt.Digest ||
		!payload.IssuedAt.Equal(f7bInstant) || payload.TaxpayerReference == "" {
		t.Fatalf("receipt event payload = %+v", payload)
	}
}

func TestF7bRefusesSecondReceiptForFiledPeriod(t *testing.T) {
	t.Parallel()
	env := newF7bEnv(t, nil)
	tin := f7bValidTIN(t, env.pack)
	f7bSeedOpen(t, env, tin)
	if rec := f7bPost(t, env.handler, f7bIntake(), f7bValidBody(t, tin),
		"f7b-first"); rec.Code != http.StatusCreated {
		t.Fatalf("first receipt = %d; body=%s", rec.Code, rec.Body.String())
	}
	before := f7bSnapshot(t, env.st)

	second := f7bPost(t, env.handler, f7bIntake(), f7bValidBody(t, tin), "f7b-second")
	f7bAssertProblem(t, second, http.StatusConflict, "/obligation", "return_already_filed")
	if got := f7bSnapshot(t, env.st); got != before {
		t.Fatalf("refused second receipt changed state: before=%s after=%s", before, got)
	}
}

func TestF7bStampDateBoundariesAndNoSequenceConsumedOnRefusal(t *testing.T) {
	t.Parallel()
	env := newF7bEnv(t, nil)
	tin := f7bValidTIN(t, env.pack)
	f7bSeedOpen(t, env, tin)
	before := f7bSnapshot(t, env.st)

	cases := []struct {
		name, stamp, pointer, reason string
	}{
		{"tomorrow", "2027-01-20", "/stamp_date", "stamp_date_in_future"},
		{"too old", "2026-12-19", "/stamp_date", "stamp_date_too_old"},
		{"malformed", "19-01-2027", "/stamp_date", "invalid_format"},
		{"missing", "", "/stamp_date", "required"},
	}
	for index, tc := range cases {
		body := f7bBody(t, tin, "vat_monthly", "2026-12-01", tc.stamp, "A")
		rec := f7bPost(t, env.handler, f7bIntake(), body, fmt.Sprintf("f7b-stamp-%d", index))
		f7bAssertProblem(t, rec, http.StatusUnprocessableEntity, tc.pointer, tc.reason)
		if got := f7bSnapshot(t, env.st); got != before {
			t.Fatalf("%s changed state: before=%s after=%s", tc.name, before, got)
		}
	}

	oldest := "2026-12-20"
	accepted := f7bPost(t, env.handler, f7bIntake(),
		f7bBody(t, tin, "vat_monthly", "2026-12-01", oldest, "A"), "f7b-oldest")
	view := f7bDecodeDocument(t, accepted, http.StatusCreated)
	if view.StampDate != oldest || view.Receipt.Reference != "receipt-000001" ||
		view.Receipt.FiledOn != oldest {
		t.Fatalf("oldest accepted receipt = %+v", view)
	}
}

func TestF7bIdempotentRetryCreatesOneDocumentAndReceipt(t *testing.T) {
	t.Parallel()
	env := newF7bEnv(t, nil)
	tin := f7bValidTIN(t, env.pack)
	f7bSeedOpen(t, env, tin)
	body := f7bValidBody(t, tin)

	first := f7bPost(t, env.handler, f7bIntake(), body, "f7b-retry")
	f7bDecodeDocument(t, first, http.StatusCreated)
	before := f7bSnapshot(t, env.st)

	second := f7bPost(t, env.handler, f7bIntake(), body, "f7b-retry")
	f7bDecodeDocument(t, second, http.StatusCreated)
	if strings.TrimSpace(second.Body.String()) != strings.TrimSpace(first.Body.String()) {
		t.Fatalf("idempotent reply differs: first=%s second=%s", first.Body, second.Body)
	}
	if got := f7bSnapshot(t, env.st); got != before {
		t.Fatalf("retry changed stored state: before=%s after=%s", before, got)
	}
	var docs, receipts, events int
	if err := env.st.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM paper_document),
		(SELECT count(*) FROM filing_receipt),
		(SELECT count(*) FROM outbox)`).Scan(&docs, &receipts, &events); err != nil {
		t.Fatalf("count receipt rows: %v", err)
	}
	if docs != 1 || receipts != 1 || events != 1 {
		t.Fatalf("rows after retry = documents %d receipts %d events %d, want 1/1/1",
			docs, receipts, events)
	}

	conflict := f7bPost(t, env.handler, f7bIntake(),
		f7bBody(t, tin, "vat_monthly", "2026-12-01", "2027-01-18", "A"), "f7b-retry")
	f7bAssertProblem(t, conflict, http.StatusConflict, "/idempotency_key", "idempotency_key_conflict")
	if got := f7bSnapshot(t, env.st); got != before {
		t.Fatalf("key conflict changed stored state: before=%s after=%s", before, got)
	}
}

func TestF7bElectronicFilingGateAndChannelRules(t *testing.T) {
	t.Parallel()
	pack := f7bPack(t)
	tin := f7bValidTIN(t, pack)
	large := newF7bEnv(t, pack)
	f7bSeedRegistration(t, large.st, "typereg-large", tin, "principal-owner", "A", "large")
	f7bSeedObligation(t, large.st, "ob-large", "typereg-large", "2026-12-01", "2027-01-01", "open")
	before := f7bSnapshot(t, large.st)
	rec := f7bPost(t, large.handler, f7bIntake("large"), f7bValidBody(t, tin), "f7b-large")
	f7bAssertProblem(t, rec, http.StatusConflict, "/channel", "electronic_filing_required")
	if got := f7bSnapshot(t, large.st); got != before {
		t.Fatalf("refused electronic gate changed state: before=%s after=%s", before, got)
	}

	noCounter := f7bPackWithoutCounter(t, pack)
	closed := newF7bEnv(t, noCounter)
	f7bSeedOpen(t, closed, tin)
	before = f7bSnapshot(t, closed.st)
	rec = f7bPost(t, closed.handler, f7bIntake(), f7bValidBody(t, tin), "f7b-no-counter")
	f7bAssertProblem(t, rec, http.StatusConflict, "/channel", "channel_not_allowed")
	if got := f7bSnapshot(t, closed.st); got != before {
		t.Fatalf("refused channel changed state: before=%s after=%s", before, got)
	}
}

func f7bPackWithoutCounter(t *testing.T, base *countrypack.Pack) *countrypack.Pack {
	t.Helper()
	copied := *base
	copied.Filing = base.Filing
	copied.Filing.Definitions = append([]countrypack.ReturnDefinition(nil),
		base.Filing.Definitions...)
	for i := range copied.Filing.Definitions {
		def := copied.Filing.Definitions[i]
		if def.ReturnType != "vat_monthly" {
			continue
		}
		def.Channels = slices.DeleteFunc(append([]string(nil), def.Channels...),
			func(channel string) bool { return channel == countrypack.ReturnChannelCounter })
		copied.Filing.Definitions[i] = def
	}
	return &copied
}

func TestF7bRefusesObligationNotOpen(t *testing.T) {
	t.Parallel()
	env := newF7bEnv(t, nil)
	tin := f7bValidTIN(t, env.pack)
	f7bSeedRegistration(t, env.st, "typereg-1", tin, "principal-owner", "A", "small")
	f7bSeedObligation(t, env.st, "ob-scheduled", "typereg-1", "2027-01-01", "2027-02-01", "scheduled")
	f7bSeedObligation(t, env.st, "ob-cancelled", "typereg-1", "2026-11-01", "2026-12-01", "cancelled")
	f7bSeedObligation(t, env.st, "ob-waived", "typereg-1", "2026-10-01", "2026-11-01", "waived")
	before := f7bSnapshot(t, env.st)
	cases := []struct {
		name, period, reason string
	}{
		{"scheduled", "2027-01-01", "obligation_not_open"},
		{"cancelled", "2026-11-01", "obligation_cancelled"},
		{"waived", "2026-10-01", "obligation_waived"},
	}
	for _, tc := range cases {
		body := f7bBody(t, tin, "vat_monthly", tc.period, f7bStampDate, "A")
		rec := f7bPost(t, env.handler, f7bIntake(), body, "f7b-"+tc.name)
		f7bAssertProblem(t, rec, http.StatusConflict, "/obligation", tc.reason)
		if got := f7bSnapshot(t, env.st); got != before {
			t.Fatalf("%s refusal changed state: before=%s after=%s", tc.name, before, got)
		}
	}
}

func TestF7bObligationStateRules(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		obligation filing.Obligation
		reason     string
	}{
		{"filed", filing.Obligation{State: "filed"}, "return_already_filed"},
		{"filed return on live state", filing.Obligation{
			State: filing.ObligationOpen, FiledReturn: "return-1",
		}, "return_already_filed"},
		{"scheduled", filing.Obligation{State: filing.ObligationScheduled}, "obligation_not_open"},
		{"cancelled", filing.Obligation{State: filing.ObligationCancelled}, "obligation_cancelled"},
		{"waived", filing.Obligation{State: filing.ObligationWaived}, "obligation_waived"},
		{"unknown", filing.Obligation{State: "unknown"}, "invalid_state"},
	}
	for _, tc := range cases {
		err := checkPaperObligation(tc.obligation)
		if err == nil {
			t.Fatalf("%s error = nil, want conflict %s", tc.name, tc.reason)
		}
		fields, ok := api.ConflictFields(err)
		if !ok || len(fields) != 1 || fields[0].Reason != tc.reason ||
			fields[0].Pointer != "/obligation" || fields[0].Detail == "" {
			t.Fatalf("%s conflict = %+v (%v), want /obligation %s",
				tc.name, fields, ok, tc.reason)
		}
	}
	for _, state := range []string{
		filing.ObligationOpen, filing.ObligationOverdue, filing.ObligationEscalated,
	} {
		if err := checkPaperObligation(filing.Obligation{State: state}); err != nil {
			t.Fatalf("state %s refused: %v", state, err)
		}
	}
}

func TestF7bValidationRefusesBadValuesWithoutWriting(t *testing.T) {
	t.Parallel()
	if (&ValidationError{Issues: []api.FieldError{{}}}).Error() == "" {
		t.Fatal("ValidationError message is empty")
	}
	env := newF7bEnv(t, nil)
	tin := f7bValidTIN(t, env.pack)
	f7bSeedOpen(t, env, tin)
	before := f7bSnapshot(t, env.st)
	cases := []struct {
		name                    string
		tin, returnType, period string
		stamp, office           string
		pointer, reason         string
	}{
		{"missing tin", "", "vat_monthly", "2026-12-01", f7bStampDate, "A", "/tin", "required"},
		{"malformed tin", "123", "vat_monthly", "2026-12-01", f7bStampDate, "A", "/tin", "invalid_tin"},
		{"missing return type", tin, "", "2026-12-01", f7bStampDate, "A", "/return_type", "required"},
		{"unknown return type", tin, "unknown_form", "2026-12-01", f7bStampDate, "A", "/return_type", "unknown_code"},
		{"missing period", tin, "vat_monthly", "", f7bStampDate, "A", "/period_start", "required"},
		{"malformed period", tin, "vat_monthly", "2026-13-01", f7bStampDate, "A", "/period_start", "invalid_format"},
		{"missing office", tin, "vat_monthly", "2026-12-01", f7bStampDate, "", "/office", "required"},
	}
	for index, tc := range cases {
		body := f7bBody(t, tc.tin, tc.returnType, tc.period, tc.stamp, tc.office)
		rec := f7bPost(t, env.handler, f7bIntake(), body, fmt.Sprintf("f7b-bad-%d", index))
		f7bAssertProblem(t, rec, http.StatusUnprocessableEntity, tc.pointer, tc.reason)
		if got := f7bSnapshot(t, env.st); got != before {
			t.Fatalf("%s changed state: before=%s after=%s", tc.name, before, got)
		}
	}
	accepted := f7bPost(t, env.handler, f7bIntake(), f7bValidBody(t, tin), "f7b-after-bad")
	view := f7bDecodeDocument(t, accepted, http.StatusCreated)
	if view.Receipt.Reference != "receipt-000001" {
		t.Fatalf("receipt after refused table = %q, want receipt-000001", view.Receipt.Reference)
	}
}

func TestF7bAuthorizationRefusalsAndReadAccess(t *testing.T) {
	t.Parallel()
	env := newF7bEnv(t, nil)
	tin := f7bValidTIN(t, env.pack)
	f7bSeedOpen(t, env, tin)
	body := f7bValidBody(t, tin)
	before := f7bSnapshot(t, env.st)

	f7bAssertProblem(t, f7bPost(t, env.handler, f7bApplicant(), body, "f7b-applicant"),
		http.StatusForbidden, "/roles", "role_missing")
	f7bAssertProblem(t, f7bPost(t, env.handler, f7bChecker(), body, "f7b-checker"),
		http.StatusForbidden, "/roles", "role_missing")
	f7bAssertProblem(t, f7bPost(t, env.handler, f7bIntakeOfficeB(), body, "f7b-office-b"),
		http.StatusForbidden, "/office", "office_scope")
	f7bAssertProblem(t, f7bPost(t, env.handler, f7bIntakeUnassigned(), body, "f7b-unassigned"),
		http.StatusForbidden, "/office", "office_scope")
	f7bAssertProblem(t, f7bPost(t, env.handler, f7bIntake(), body, ""),
		http.StatusBadRequest, "/idempotency_key", "idempotency_key_required")
	f7bAssertProblem(t, f7bPost(t, env.handler, f7bIntake(), "{", "f7b-malformed"),
		http.StatusBadRequest, "", "")
	f7bAssertProblem(t, f7bPostNoPrincipal(t, env.handler, body, "f7b-no-principal"),
		http.StatusUnauthorized, "", "")
	getReceipts := f7bRequest(t, env.handler, f7bIntake(), http.MethodGet, PaperReceiptsPath)
	if getReceipts.Code != http.StatusMethodNotAllowed || getReceipts.Header().Get("Allow") != "POST" {
		t.Fatalf("GET paper receipts = %d Allow %q", getReceipts.Code, getReceipts.Header().Get("Allow"))
	}
	missingRoute := f7bRequest(t, env.handler, f7bIntake(), http.MethodGet, "/api/v1/unknown")
	f7bAssertProblem(t, missingRoute, http.StatusNotFound, "", "")
	if got := f7bSnapshot(t, env.st); got != before {
		t.Fatalf("refused receipt changed state: before=%s after=%s", before, got)
	}

	created := f7bDecodeDocument(t, f7bPost(t, env.handler, f7bIntake(), body, "f7b-created"),
		http.StatusCreated)
	after := f7bSnapshot(t, env.st)
	f7bAssertProblem(t, f7bGet(t, env.handler, f7bApplicant(), http.MethodGet, created.Reference),
		http.StatusForbidden, "/roles", "role_missing")
	f7bAssertProblem(t, f7bGet(t, env.handler, f7bIntakeOfficeB(), http.MethodGet, created.Reference),
		http.StatusForbidden, "/office", "office_scope")
	f7bAssertProblem(t, f7bGetNoPrincipal(t, env.handler, created.Reference),
		http.StatusUnauthorized, "", "")
	f7bAssertProblem(t, f7bGet(t, env.handler, f7bIntake(), http.MethodGet, "paper-missing"),
		http.StatusNotFound, "", "")
	postDoc := f7bGet(t, env.handler, f7bIntake(), http.MethodPost, created.Reference)
	if postDoc.Code != http.StatusMethodNotAllowed || postDoc.Header().Get("Allow") != "GET" {
		t.Fatalf("POST paper document = %d Allow %q", postDoc.Code, postDoc.Header().Get("Allow"))
	}
	read := f7bDecodeDocument(t, f7bGet(t, env.handler, f7bIntake(),
		http.MethodGet, created.Reference), http.StatusOK)
	if read.Reference != created.Reference || !reflect.DeepEqual(read.Receipt, created.Receipt) {
		t.Fatalf("read after refusals = %+v, want %+v", read, created)
	}
	if got := f7bSnapshot(t, env.st); got != after {
		t.Fatalf("refused reads changed state: before=%s after=%s", after, got)
	}
	if _, err := env.st.Exec(t.Context(),
		`UPDATE registration_view SET view_state = 'bootstrapping'
		 WHERE registration_reference = 'typereg-1'`); err != nil {
		t.Fatalf("mark view bootstrapping: %v", err)
	}
	f7bAssertProblem(t, f7bGet(t, env.handler, f7bIntake(), http.MethodGet, created.Reference),
		http.StatusConflict, "/registration_reference", "registration_view_not_ready")
}

func TestF7bSignerFailureRollsBackReceipt(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		opts []ServiceOption
	}{
		{"error", []ServiceOption{WithReceiptSigner(f7bFailSigner{})}},
		{"empty signature", []ServiceOption{WithReceiptSigner(f7bEmptySigner{})}},
		{"missing signer", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var env *f7bEnv
			if tc.opts == nil {
				st := openF7bStore(t)
				pack := f7bPack(t)
				c := &f7bClock{at: f7bInstant}
				env = &f7bEnv{handler: NewHandler(st, pack, c), st: st, pack: pack, clock: c}
			} else {
				env = newF7bEnv(t, nil, tc.opts...)
			}
			tin := f7bValidTIN(t, env.pack)
			f7bSeedOpen(t, env, tin)
			before := f7bSnapshot(t, env.st)
			rec := f7bPost(t, env.handler, f7bIntake(), f7bValidBody(t, tin),
				"f7b-signer-fail-"+tc.name)
			f7bAssertProblem(t, rec, http.StatusInternalServerError, "", "")
			if got := f7bSnapshot(t, env.st); got != before {
				t.Fatalf("signer failure changed state: before=%s after=%s", before, got)
			}
		})
	}
}

func TestF7bServiceUnavailableRefuses(t *testing.T) {
	t.Parallel()
	var nilService *Service
	if _, err := nilService.CreateReceipt(t.Context(), f7bIntake(), ReceiptInput{}); err == nil {
		t.Fatal("nil service CreateReceipt succeeded, want error")
	}
	if _, err := nilService.GetDocument(t.Context(), f7bIntake(), "paper-1"); err == nil {
		t.Fatal("nil service GetDocument succeeded, want error")
	}
	pack := f7bPack(t)
	service := NewService(nil, pack, nil)
	if _, err := service.CreateReceipt(t.Context(), f7bIntake(), ReceiptInput{}); err == nil {
		t.Fatal("unavailable store CreateReceipt succeeded, want error")
	}
	if _, err := service.GetDocument(t.Context(), f7bIntake(), "paper-1"); err == nil {
		t.Fatal("unavailable store GetDocument succeeded, want error")
	}
}

func TestF7bRefusesMissingReturnDefinition(t *testing.T) {
	t.Parallel()
	pack := f7bPackWithoutDefinition(t)
	env := newF7bEnv(t, pack)
	tin := f7bValidTIN(t, pack)
	f7bSeedOpen(t, env, tin)
	before := f7bSnapshot(t, env.st)
	rec := f7bPost(t, env.handler, f7bIntake(), f7bValidBody(t, tin), "f7b-no-definition")
	f7bAssertProblem(t, rec, http.StatusUnprocessableEntity, "/return_type", "definition_not_found")
	if got := f7bSnapshot(t, env.st); got != before {
		t.Fatalf("missing definition changed state: before=%s after=%s", before, got)
	}
}

func f7bPackWithoutDefinition(t *testing.T) *countrypack.Pack {
	t.Helper()
	copied := *f7bPack(t)
	defs := make([]countrypack.ReturnDefinition, 0, len(copied.Filing.Definitions))
	for _, def := range copied.Filing.Definitions {
		if def.ReturnType != "vat_monthly" {
			defs = append(defs, def)
		}
	}
	copied.Filing.Definitions = defs
	return &copied
}

func TestF7bConcurrentDifferentKeysCreateOneReceipt(t *testing.T) {
	t.Parallel()
	env := newF7bEnv(t, nil)
	tin := f7bValidTIN(t, env.pack)
	f7bSeedOpen(t, env, tin)
	body := f7bValidBody(t, tin)

	start := make(chan struct{})
	recs := make([]*httptest.ResponseRecorder, 2)
	var wg sync.WaitGroup
	for i, key := range []string{"f7b-race-a", "f7b-race-b"} {
		wg.Add(1)
		go func(i int, key string) {
			defer wg.Done()
			<-start
			recs[i] = f7bPost(t, env.handler, f7bIntake(), body, key)
		}(i, key)
	}
	close(start)
	wg.Wait()

	created, refused := 0, 0
	for _, rec := range recs {
		switch rec.Code {
		case http.StatusCreated:
			created++
		case http.StatusConflict:
			refused++
			f7bAssertProblem(t, rec, http.StatusConflict, "/obligation", "return_already_filed")
		default:
			t.Fatalf("unexpected race status %d: %s", rec.Code, rec.Body.String())
		}
	}
	if created != 1 || refused != 1 {
		t.Fatalf("race created=%d refused=%d, want one each", created, refused)
	}
	var docs, receipts, events, history int
	if err := env.st.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM paper_document),
		(SELECT count(*) FROM filing_receipt),
		(SELECT count(*) FROM outbox),
		(SELECT count(*) FROM obligation_history)`).Scan(&docs, &receipts, &events, &history); err != nil {
		t.Fatalf("count race rows: %v", err)
	}
	if docs != 1 || receipts != 1 || events != 1 || history != 1 {
		t.Fatalf("race rows = docs %d receipts %d events %d history %d, want 1 each",
			docs, receipts, events, history)
	}
}
