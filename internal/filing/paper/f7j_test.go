package paper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	f7jPointerOfficer = "/officer"
	f7jPointerRoles   = "/roles"
	f7jPointerOffice  = "/office"
	f7jPointerState   = "/state"
	f7jPointerBatch   = "/batch"
	f7jPointerPass    = "/pass"

	f7jReasonSeparation      = "separation_of_duties"
	f7jReasonRoleMissing     = "role_missing"
	f7jReasonOfficeScope     = "office_scope"
	f7jReasonCaptureComplete = "capture_already_complete"
	f7jReasonNotAllocated    = "capture_not_allocated"
	f7jReasonPassTaken       = "capture_pass_taken"

	f7jSalesBox     = "box_01_std_sales"
	f7jOutputBox    = "box_02_output_vat"
	f7jNetBox       = "box_05_net_tax_due"
	f7jSalesAmount  = "250000.00"
	f7jChangedSales = "250001.00"
)

func f7jNewEnv(t *testing.T, pack *countrypack.Pack) *f7bEnv {
	t.Helper()
	return newF7bEnv(t, pack, WithReceiptSigner(f7bFakeSigner{}),
		WithCaptureOfficers(f7iOfficers()))
}

func f7jFields() map[string]any {
	return map[string]any{
		f7jSalesBox:  f7jSalesAmount,
		f7jOutputBox: "25000.00",
		f7jNetBox:    "15000.00",
	}
}

func f7jBody(t *testing.T, fields map[string]any) string {
	t.Helper()
	data, err := json.Marshal(map[string]any{"fields": fields})
	if err != nil {
		t.Fatalf("encode capture attempt body: %v", err)
	}
	return string(data)
}

func f7jCopyFields(fields map[string]any) map[string]any {
	copied := make(map[string]any, len(fields))
	for key, value := range fields {
		copied[key] = value
	}
	return copied
}

func f7jPath(document string) string {
	return "/api/v1/paper-documents/" + document + "/capture-attempts"
}

func f7jPost(t *testing.T, handler http.Handler, actor auth.Principal,
	document, body string,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(auth.WithPrincipal(t.Context(), actor),
		http.MethodPost, f7jPath(document), strings.NewReader(body))
	if body == "" {
		req.Body = http.NoBody
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func f7jPostNoPrincipal(t *testing.T, handler http.Handler, document, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
		f7jPath(document), strings.NewReader(body))
	if body == "" {
		req.Body = http.NoBody
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func f7jDecodeAttempt(t *testing.T, rec *httptest.ResponseRecorder) CaptureAttemptView {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("capture attempt status = %d, want 200; body=%s",
			rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("capture attempt Content-Type = %q, want application/json", got)
	}
	var view CaptureAttemptView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode capture attempt: %v; body=%s", err, rec.Body.String())
	}
	return view
}

func f7jAllocatedDoc(t *testing.T, env *f7bEnv) string {
	t.Helper()
	batch := f7iReceivedBatch(t, env, 1)
	f7iAllocate(t, env)
	if len(batch.Documents) != 1 {
		t.Fatalf("received batch documents = %d, want 1", len(batch.Documents))
	}
	return batch.Documents[0].Reference
}

func f7jSave(t *testing.T, env *f7bEnv, actor auth.Principal,
	document string, fields map[string]any,
) CaptureAttemptView {
	t.Helper()
	return f7jDecodeAttempt(t, f7jPost(t, env.handler, actor, document,
		f7jBody(t, fields)))
}

func f7jSnapshot(t *testing.T, env *f7bEnv) string {
	t.Helper()
	var attempts string
	if err := env.st.QueryRow(t.Context(),
		`SELECT COALESCE(string_agg(to_jsonb(a)::text, ',' ORDER BY a.document, a.pass_no), '')
		 FROM capture_attempt a`).Scan(&attempts); err != nil {
		t.Fatalf("read F7j capture attempts: %v", err)
	}
	return f7fSnapshot(t, env.st) + "|" + attempts
}

func f7jAssertRefusal(t *testing.T, env *f7bEnv, before string,
	rec *httptest.ResponseRecorder, status int, pointer, reason string,
) {
	t.Helper()
	f7bAssertProblem(t, rec, status, pointer, reason)
	if got := f7jSnapshot(t, env); got != before {
		t.Fatalf("capture refusal changed paper state: before=%s after=%s", before, got)
	}
}

func f7jDocumentState(t *testing.T, env *f7bEnv, document string) (string, int) {
	t.Helper()
	var state string
	var revision int
	if err := env.st.QueryRow(t.Context(),
		`SELECT state, revision FROM paper_document WHERE reference = $1`, document).
		Scan(&state, &revision); err != nil {
		t.Fatalf("read paper document %s state: %v", document, err)
	}
	return state, revision
}

func f7jAssertFields(t *testing.T, got map[string]json.RawMessage, want map[string]any) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("capture attempt fields = %d, want %d", len(got), len(want))
	}
	for key, value := range want {
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("encode want field %s: %v", key, err)
		}
		if string(got[key]) != string(encoded) {
			t.Fatalf("capture attempt field %s = %s, want %s", key, got[key], encoded)
		}
	}
}

func TestF7jDoubleCaptureBlindSeparationAndAgreement(t *testing.T) {
	t.Parallel()
	env := f7jNewEnv(t, nil)
	document := f7jAllocatedDoc(t, env)
	officerA := f7iOfficer(f7iCaptureA, "A")
	officerB := f7iOfficer(f7iCaptureB, "A")
	fields := f7jFields()

	saved := f7jSave(t, env, officerA, document, fields)
	if saved.Document != document || saved.PassNo != 1 ||
		saved.Officer != f7iCaptureA || saved.DocumentState != DocumentStateInCapture ||
		!saved.Completed || saved.CompletedAt == nil ||
		!saved.CompletedAt.Equal(f7bInstant) || saved.DocumentRevision != 3 {
		t.Fatalf("first capture pass = %+v", saved)
	}
	f7jAssertFields(t, saved.Fields, fields)
	if state, revision := f7jDocumentState(t, env, document); state != DocumentStateInCapture || revision != 3 {
		t.Fatalf("document after pass 1 = %s rev %d, want in_capture rev 3", state, revision)
	}

	f7jAssertSeparation(t, env, document, officerA)
	f7jAssertBlindWorkspace(t, env, document, officerB)
	f7jAssertAgreement(t, env, document, officerB)
}

func f7jAssertSeparation(t *testing.T, env *f7bEnv, document string, officerA auth.Principal) {
	t.Helper()
	fields := f7jFields()
	before := f7jSnapshot(t, env)
	f7jAssertRefusal(t, env, before,
		f7jPost(t, env.handler, officerA, document, ""),
		http.StatusForbidden, f7jPointerOfficer, f7jReasonSeparation)
	f7jAssertRefusal(t, env, before,
		f7jPost(t, env.handler, officerA, document, f7jBody(t, fields)),
		http.StatusForbidden, f7jPointerOfficer, f7jReasonSeparation)
	f7jAssertRefusal(t, env, before,
		f7bGet(t, env.handler, officerA, http.MethodGet, document),
		http.StatusForbidden, f7jPointerOfficer, f7jReasonSeparation)

	if _, err := env.st.Exec(t.Context(),
		`INSERT INTO capture_attempt (document, pass_no, officer, content, completed_at)
		 VALUES ($1, 2, $2, '{"fields":{}}'::jsonb, $3)`,
		document, f7iCaptureA, f7bInstant); err == nil ||
		!strings.Contains(err.Error(), "different officers") {
		t.Fatalf("direct capture attempt insert by the first officer = %v, want distinct-officer refusal", err)
	}
	if got := f7jSnapshot(t, env); got != before {
		t.Fatalf("direct insert changed paper state: before=%s after=%s", before, got)
	}
}

func f7jAssertBlindWorkspace(t *testing.T, env *f7bEnv, document string, officerB auth.Principal) {
	t.Helper()
	before := f7jSnapshot(t, env)
	openedRec := f7jPost(t, env.handler, officerB, document, "")
	opened := f7jDecodeAttempt(t, openedRec)
	if opened.PassNo != 2 || opened.Officer != f7iCaptureB ||
		opened.DocumentState != DocumentStateInCapture || opened.Completed ||
		opened.CompletedAt != nil || opened.Fields == nil || len(opened.Fields) != 0 {
		t.Fatalf("opened second pass = %+v; body=%s", opened, openedRec.Body.String())
	}

	readRec := f7bGet(t, env.handler, officerB, http.MethodGet, document)
	read := f7bDecodeDocument(t, readRec, http.StatusOK)
	if read.Capture == nil || read.Capture.PassNo != 2 ||
		read.Capture.Fields == nil || len(read.Capture.Fields) != 0 {
		t.Fatalf("second pass document read = %+v; body=%s", read, readRec.Body.String())
	}
	for key, value := range f7jFields() {
		for _, response := range []string{openedRec.Body.String(), readRec.Body.String()} {
			if strings.Contains(response, key) || strings.Contains(response, fmt.Sprint(value)) {
				t.Fatalf("second pass revealed first pass field %s: %s", key, response)
			}
		}
	}
	if got := f7jSnapshot(t, env); got != before {
		t.Fatalf("opening a pass changed paper state: before=%s after=%s", before, got)
	}
}

func f7jAssertAgreement(t *testing.T, env *f7bEnv, document string, officerB auth.Principal) {
	t.Helper()
	fields := f7jFields()
	captured := f7jSave(t, env, officerB, document, fields)
	if captured.PassNo != 2 || captured.Officer != f7iCaptureB ||
		captured.DocumentState != captureStateCaptured || !captured.Completed ||
		captured.DocumentRevision != 4 {
		t.Fatalf("second capture pass = %+v", captured)
	}
	f7jAssertFields(t, captured.Fields, fields)
	if state, revision := f7jDocumentState(t, env, document); state != captureStateCaptured || revision != 4 {
		t.Fatalf("document after matching passes = %s rev %d, want captured rev 4", state, revision)
	}
	var attempts, officers int
	if err := env.st.QueryRow(t.Context(),
		`SELECT count(*), count(DISTINCT officer) FROM capture_attempt WHERE document = $1`,
		document).Scan(&attempts, &officers); err != nil {
		t.Fatalf("count capture attempts: %v", err)
	}
	if attempts != 2 || officers != 2 {
		t.Fatalf("capture attempts = %d by %d officers, want 2 by 2", attempts, officers)
	}
	if read := f7bDecodeDocument(t, f7bGet(t, env.handler, officerB,
		http.MethodGet, document), http.StatusOK); read.Capture != nil {
		t.Fatalf("captured document still exposed capture workspace: %+v", read.Capture)
	}

	completed := f7jSnapshot(t, env)
	f7jAssertRefusal(t, env, completed,
		f7jPost(t, env.handler, officerB, document, ""),
		http.StatusConflict, f7jPointerState, f7jReasonCaptureComplete)
	f7jAssertRefusal(t, env, completed,
		f7jPost(t, env.handler, officerB, document, f7jBody(t, fields)),
		http.StatusConflict, f7jPointerState, f7jReasonCaptureComplete)
}

func TestF7jOpenMovesBatchedDocumentToCapture(t *testing.T) {
	t.Parallel()
	env := f7jNewEnv(t, nil)
	batch := f7iReceivedBatch(t, env, 1)
	f7iAllocate(t, env)
	document := batch.Documents[0].Reference
	officerA := f7iOfficer(f7iCaptureA, "A")

	rec := f7jPost(t, env.handler, officerA, document, "{}")
	opened := f7jDecodeAttempt(t, rec)
	if opened.PassNo != 1 || opened.DocumentState != DocumentStateInCapture ||
		opened.Completed || len(opened.Fields) != 0 || opened.DocumentRevision != 3 {
		t.Fatalf("opened first pass = %+v; body=%s", opened, rec.Body.String())
	}
	if state, revision := f7jDocumentState(t, env, document); state != DocumentStateInCapture || revision != 3 {
		t.Fatalf("opened document = %s rev %d, want in_capture rev 3", state, revision)
	}
	var attempts int
	if err := env.st.QueryRow(t.Context(),
		`SELECT count(*) FROM capture_attempt WHERE document = $1`, document).
		Scan(&attempts); err != nil {
		t.Fatalf("count opened capture attempts: %v", err)
	}
	if attempts != 0 {
		t.Fatalf("opened capture attempts = %d, want none before saving", attempts)
	}

	saved := f7jSave(t, env, officerA, document, f7jFields())
	if saved.PassNo != 1 || saved.DocumentState != DocumentStateInCapture ||
		saved.DocumentRevision != 3 || !saved.Completed {
		t.Fatalf("saved first pass after open = %+v", saved)
	}
}

func TestF7jDifferingPassesStayInCapture(t *testing.T) {
	t.Parallel()
	env := f7jNewEnv(t, nil)
	document := f7jAllocatedDoc(t, env)
	officerA := f7iOfficer(f7iCaptureA, "A")
	officerB := f7iOfficer(f7iCaptureB, "A")
	fields := f7jFields()
	f7jSave(t, env, officerA, document, fields)

	different := f7jCopyFields(fields)
	different[f7jSalesBox] = f7jChangedSales
	saved := f7jSave(t, env, officerB, document, different)
	if saved.DocumentState != DocumentStateInCapture || !saved.Completed ||
		saved.DocumentRevision != 3 {
		t.Fatalf("differing second pass = %+v, want in_capture unchanged", saved)
	}
	if state, revision := f7jDocumentState(t, env, document); state != DocumentStateInCapture || revision != 3 {
		t.Fatalf("document with differing passes = %s rev %d, want in_capture rev 3", state, revision)
	}
	before := f7jSnapshot(t, env)
	read := f7bDecodeDocument(t, f7bGet(t, env.handler, officerB, http.MethodGet, document), http.StatusOK)
	if read.Capture != nil {
		t.Fatalf("two saved passes exposed another workspace: %+v", read.Capture)
	}
	f7jAssertRefusal(t, env, before,
		f7jPost(t, env.handler, officerA, document, ""),
		http.StatusConflict, f7jPointerState, f7jReasonCaptureComplete)
}

func TestF7jSingleCaptureNeedsOnePass(t *testing.T) {
	t.Parallel()
	env := f7jNewEnv(t, f7ePackWithCaptureMode(t, countrypack.CaptureModeSingle))
	document := f7jAllocatedDoc(t, env)
	officerA := f7iOfficer(f7iCaptureA, "A")
	saved := f7jSave(t, env, officerA, document, f7jFields())
	if saved.PassNo != 1 || saved.DocumentState != captureStateCaptured ||
		!saved.Completed || saved.DocumentRevision != 4 {
		t.Fatalf("single capture pass = %+v", saved)
	}
	if state, _ := f7jDocumentState(t, env, document); state != captureStateCaptured {
		t.Fatalf("single capture document state = %s, want captured", state)
	}
	before := f7jSnapshot(t, env)
	f7jAssertRefusal(t, env, before,
		f7jPost(t, env.handler, officerA, document, f7jBody(t, f7jFields())),
		http.StatusConflict, f7jPointerState, f7jReasonCaptureComplete)
}

func TestF7jFrontCaptureSinglePassByIntakeOfficer(t *testing.T) {
	t.Parallel()
	env := f7jNewEnv(t, f7ePackWithCaptureMode(t, countrypack.CaptureModeFront))
	tin := f7bValidTIN(t, env.pack)
	f7bSeedOpen(t, env, tin)
	created := f7bDecodeDocument(t, f7bPost(t, env.handler, f7bIntake(),
		f7bValidBody(t, tin), "f7j-front"), http.StatusCreated)
	if created.State != DocumentStateInCapture || created.CaptureMode != countrypack.CaptureModeFront {
		t.Fatalf("front document = %+v, want in_capture", created)
	}
	read := f7bDecodeDocument(t, f7bGet(t, env.handler, f7bIntake(),
		http.MethodGet, created.Reference), http.StatusOK)
	if read.Capture == nil || read.Capture.PassNo != 1 || len(read.Capture.Fields) != 0 {
		t.Fatalf("front capture workspace = %+v, want blank pass 1", read.Capture)
	}
	saved := f7jSave(t, env, f7bIntake(), created.Reference, f7jFields())
	if saved.PassNo != 1 || saved.DocumentState != captureStateCaptured ||
		saved.Officer != "principal-intake-a" || !saved.Completed {
		t.Fatalf("front capture pass = %+v", saved)
	}
	if state, _ := f7jDocumentState(t, env, created.Reference); state != captureStateCaptured {
		t.Fatalf("front capture document state = %s, want captured", state)
	}
	done := f7bDecodeDocument(t, f7bGet(t, env.handler, f7bIntake(),
		http.MethodGet, created.Reference), http.StatusOK)
	if done.Capture != nil {
		t.Fatalf("captured document workspace = %+v, want none", done.Capture)
	}
}

func TestF7jRefusesUnallocatedWrongRoleScopeAndBadContent(t *testing.T) {
	t.Parallel()
	env := f7jNewEnv(t, nil)
	batch := f7iReceivedBatch(t, env, 1)
	document := batch.Documents[0].Reference
	officerA := f7iOfficer(f7iCaptureA, "A")
	officerB := f7iOfficer(f7iCaptureB, "A")
	if read := f7bDecodeDocument(t, f7bGet(t, env.handler, officerA,
		http.MethodGet, document), http.StatusOK); read.Capture != nil {
		t.Fatalf("unallocated document exposed capture workspace: %+v", read.Capture)
	}

	before := f7jSnapshot(t, env)
	f7jAssertRefusal(t, env, before,
		f7jPost(t, env.handler, officerA, document, ""),
		http.StatusConflict, f7jPointerBatch, f7jReasonNotAllocated)
	f7jAssertRefusal(t, env, before,
		f7jPost(t, env.handler, officerA, document, f7jBody(t, f7jFields())),
		http.StatusConflict, f7jPointerBatch, f7jReasonNotAllocated)

	f7iAllocate(t, env)
	f7jSave(t, env, officerA, document, f7jFields())
	before = f7jSnapshot(t, env)
	for _, tc := range []struct {
		name    string
		actor   auth.Principal
		body    string
		status  int
		pointer string
		reason  string
	}{
		{name: "applicant", actor: f7bApplicant(), body: "", status: http.StatusForbidden,
			pointer: f7jPointerRoles, reason: f7jReasonRoleMissing},
		{name: "dispatch officer", actor: f7fDispatch("A"), body: "",
			status: http.StatusForbidden, pointer: f7jPointerRoles, reason: f7jReasonRoleMissing},
		{name: "intake on double", actor: f7bIntake(), body: "",
			status: http.StatusForbidden, pointer: f7jPointerRoles, reason: f7jReasonRoleMissing},
		{name: "missing office", actor: f7iOfficer(f7iCaptureB, ""), status: http.StatusForbidden,
			pointer: f7jPointerOffice, reason: f7jReasonOfficeScope},
		{name: "office B", actor: f7iOfficer("principal-capture-c", "B"), body: "",
			status: http.StatusForbidden, pointer: f7jPointerOffice, reason: f7jReasonOfficeScope},
		{name: "first officer opens second", actor: officerA, body: "",
			status: http.StatusForbidden, pointer: f7jPointerOfficer,
			reason: f7jReasonSeparation},
		{name: "first officer saves second", actor: officerA,
			body: f7jBody(t, f7jFields()), status: http.StatusForbidden,
			pointer: f7jPointerOfficer, reason: f7jReasonSeparation},
		{name: "bad money", actor: officerB,
			body:    f7jBody(t, map[string]any{f7jSalesBox: "abc"}),
			status:  http.StatusUnprocessableEntity,
			pointer: "/fields/box_01_std_sales", reason: "wrong_type"},
		{name: "unknown field", actor: officerB,
			body:    `{"fields":{"box_99_unknown":"1"}}`,
			status:  http.StatusUnprocessableEntity,
			pointer: "/fields/box_99_unknown", reason: "unknown_field"},
		{name: "malformed body", actor: officerB, body: "{",
			status: http.StatusBadRequest},
		{name: "unknown body field", actor: officerB, body: `{"other":true}`,
			status: http.StatusBadRequest},
	} {
		f7jAssertRefusal(t, env, before,
			f7jPost(t, env.handler, tc.actor, document, tc.body),
			tc.status, tc.pointer, tc.reason)
	}
	f7jAssertRefusal(t, env, before,
		f7jPost(t, env.handler, officerB, "paper-missing", ""),
		http.StatusNotFound, "", "")
	f7jAssertRefusal(t, env, before,
		f7jPostNoPrincipal(t, env.handler, document, ""),
		http.StatusUnauthorized, "", "")
	item := f7bRequest(t, env.handler, officerB, http.MethodGet, f7jPath(document))
	f7jAssertRefusal(t, env, before, item, http.StatusMethodNotAllowed, "", "")
	if _, err := env.st.Exec(t.Context(), `UPDATE registration_view SET view_state = 'bootstrapping'`); err != nil {
		t.Fatal(err)
	}
	f7jAssertRefusal(t, env, f7jSnapshot(t, env),
		f7jPost(t, env.handler, officerB, document, ""),
		http.StatusConflict, "/registration_reference", "registration_view_not_ready")
}

func TestF7jRefusesReceivedAndBarcodeDocuments(t *testing.T) {
	t.Parallel()
	t.Run("received document", func(t *testing.T) {
		t.Parallel()
		env := f7jNewEnv(t, nil)
		tin := f7bValidTIN(t, env.pack)
		docs := f7fSeedVATReceipts(t, env, "typereg-f7j-received", tin, 1)
		before := f7jSnapshot(t, env)
		f7jAssertRefusal(t, env, before,
			f7jPost(t, env.handler, f7iOfficer(f7iCaptureA, "A"),
				docs[0].Reference, ""),
			http.StatusConflict, f7jPointerBatch, f7jReasonNotAllocated)
	})
	t.Run("barcode document", func(t *testing.T) {
		t.Parallel()
		env := f7jNewEnv(t, f7ePackWithCaptureMode(t, countrypack.CaptureModeBarcode))
		tin := f7bValidTIN(t, env.pack)
		f7bSeedOpen(t, env, tin)
		created := f7bDecodeDocument(t, f7bPost(t, env.handler, f7bIntake(),
			f7bValidBody(t, tin), "f7j-barcode"), http.StatusCreated)
		before := f7jSnapshot(t, env)
		f7jAssertRefusal(t, env, before,
			f7jPost(t, env.handler, f7iOfficer(f7iCaptureA, "A"),
				created.Reference, ""),
			http.StatusConflict, f7jPointerState, "invalid_state")
	})
}

func TestF7jConcurrentPassReturnsPassTaken(t *testing.T) {
	t.Parallel()
	env := f7jNewEnv(t, nil)
	document := f7jAllocatedDoc(t, env)
	officerA := f7iOfficer(f7iCaptureA, "A")
	officerB := f7iOfficer(f7iCaptureB, "A")
	f7jSave(t, env, officerA, document, f7jFields())
	before := f7jSnapshot(t, env)

	var refused *httptest.ResponseRecorder
	err := env.st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		locked, err := captureLock(ctx, tx, document)
		if err != nil {
			return err
		}
		if !locked {
			return errors.New("second pass was already locked")
		}
		req := httptest.NewRequestWithContext(auth.WithPrincipal(ctx, officerB),
			http.MethodPost, f7jPath(document), nil)
		refused = httptest.NewRecorder()
		env.handler.ServeHTTP(refused, req)
		return nil
	})
	if err != nil {
		t.Fatalf("hold capture lock: %v", err)
	}
	f7jAssertRefusal(t, env, before, refused, http.StatusConflict, f7jPointerPass, f7jReasonPassTaken)
	saved := f7jSave(t, env, officerB, document, f7jFields())
	if saved.PassNo != 2 || saved.DocumentState != captureStateCaptured {
		t.Fatalf("capture after releasing lock = %+v", saved)
	}
}

func TestF7jRefusesMissingDocument(t *testing.T) {
	t.Parallel()
	f := f7hSentBatch(t)
	missing := f.batch.Documents[0].Reference
	f7fDecodeBatch(t, f7gMove(t, f, f7gSecondDispatchOfficer(), f7gActionReceipt,
		f7hReceiptBody(f7gBatchCount-1, missing)))
	before := f7jSnapshot(t, f.env)
	f7jAssertRefusal(t, f.env, before,
		f7jPost(t, f.env.handler, f7iOfficer(f7iCaptureA, "A"), missing, ""),
		http.StatusConflict, f7jPointerState, "invalid_state")
}

func f7jAssertWriteConflict(t *testing.T, env *f7bEnv, before string, err error, pointer string, reason domain.Code) {
	t.Helper()
	var conflict *domain.Error
	if !errors.As(err, &conflict) || conflict.Code() != domain.CodeConflict ||
		conflict.Pointer() != pointer || conflict.Reason() != reason || conflict.Conflict().Detail == "" {
		t.Fatalf("capture write = %v, want conflict %s at %s", err, reason, pointer)
	}
	if got := f7jSnapshot(t, env); got != before {
		t.Fatalf("refused capture write changed paper state: %s", got)
	}
}

func TestF7jDatabaseRulesAppendOnlyAndDistinctOfficers(t *testing.T) {
	t.Parallel()
	env := f7jNewEnv(t, nil)
	document := f7jAllocatedDoc(t, env)
	f7jSave(t, env, f7iOfficer(f7iCaptureA, "A"), document, f7jFields())

	before := f7jSnapshot(t, env)
	err := env.st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := insertCaptureAttempt(ctx, tx, captureAttemptRecord{
			passNo: 1, officer: f7iCaptureB, content: []byte("{}"), completedAt: f7bInstant,
		}, document)
		return err
	})
	f7jAssertWriteConflict(t, env, before, err, f7jPointerPass, domain.ReasonCapturePassTaken)
	err = env.st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		stale := captureDocument{reference: document, state: DocumentStateInCapture, revision: 2}
		_, err := moveCaptureDocument(ctx, tx, stale, captureStateCaptured)
		return err
	})
	f7jAssertWriteConflict(t, env, before, err, f7jPointerState, domain.ReasonInvalidState)

	if _, err := env.st.Exec(t.Context(),
		`UPDATE capture_attempt SET officer = $2 WHERE document = $1 AND pass_no = 1`,
		document, f7iCaptureB); err == nil {
		t.Fatal("capture attempt update succeeded, want append-only refusal")
	}
	if got := f7jSnapshot(t, env); got != before {
		t.Fatalf("refused update changed paper state: %s", got)
	}
	if _, err := env.st.Exec(t.Context(),
		`DELETE FROM capture_attempt WHERE document = $1`, document); err == nil {
		t.Fatal("capture attempt delete succeeded, want append-only refusal")
	}
	if got := f7jSnapshot(t, env); got != before {
		t.Fatalf("refused delete changed paper state: %s", got)
	}
}

func TestF7jServiceUnavailableRefuses(t *testing.T) {
	t.Parallel()
	var nilService *Service
	if _, err := nilService.OpenCaptureAttempt(t.Context(), f7iOfficer(f7iCaptureA, "A"), "paper-1"); err == nil {
		t.Fatal("nil service OpenCaptureAttempt succeeded")
	}
	svc := NewService(nil, f7bPack(t), nil)
	if _, err := svc.RecordCaptureAttempt(t.Context(), f7iOfficer(f7iCaptureA, "A"),
		"paper-1", CaptureAttemptInput{Fields: map[string]json.RawMessage{}}); err == nil {
		t.Fatal("unavailable store RecordCaptureAttempt succeeded")
	}
}
