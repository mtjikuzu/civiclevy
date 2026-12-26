package paper

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	f7pTokenExample = "barcode-example-token"
	f7pSalesBox     = "box_01_std_sales"
	f7pOutputBox    = "box_02_output_vat"
	f7pNetBox       = "box_05_net_tax_due"
)

func f7pPost(t *testing.T, handler http.Handler, actor auth.Principal,
	body string,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(auth.WithPrincipal(t.Context(), actor),
		http.MethodPost, BarcodeDecodingPath, strings.NewReader(body))
	if body == "" {
		req.Body = http.NoBody
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func f7pPostNoPrincipal(t *testing.T, handler http.Handler, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
		BarcodeDecodingPath, strings.NewReader(body))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func f7pBody(t *testing.T, payload, document string) string {
	t.Helper()
	body := map[string]any{"payload": payload}
	if document != "" {
		body["document"] = document
	}
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode barcode decode body: %v", err)
	}
	return string(data)
}

func f7pDecode(t *testing.T, rec *httptest.ResponseRecorder) BarcodeDecodingView {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, http.StatusOK, rec.Body.String())
	}
	var view BarcodeDecodingView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode barcode reply: %v; body=%s", err, rec.Body.String())
	}
	return view
}

func f7pPayload(t *testing.T, tin string, fields map[string]any) string {
	t.Helper()
	envelope := map[string]any{
		"tin": tin, "return_type": "vat_monthly", "period_start": "2026-12-01",
		"fields": fields,
	}
	raw, err := json.Marshal(envelope)
	if err != nil {
		t.Fatalf("encode barcode envelope: %v", err)
	}
	sum := sha256.Sum256(raw)
	return "cvf1:" + hex.EncodeToString(sum[:]) + ":" +
		base64.RawURLEncoding.EncodeToString(raw)
}

func f7pUnknownTIN(t *testing.T, pack *countrypack.Pack) string {
	t.Helper()
	for serial := int64(2); serial < 1000; serial++ {
		tin, skipped, err := pack.TINRule().Issue(serial)
		if err != nil {
			t.Fatalf("issue unknown TIN for serial %d: %v", serial, err)
		}
		if !skipped && tin != "" {
			return tin
		}
	}
	t.Fatal("no issuable unknown TIN below 1000")
	return ""
}

func f7pBadChecksumPayload(t *testing.T, tin string) string {
	t.Helper()
	valid := f7pPayload(t, tin, f7pValidFields())
	parts := strings.Split(valid, ":")
	replacement := "0"
	if strings.HasPrefix(parts[1], "0") {
		replacement = "1"
	}
	return strings.Join([]string{parts[0], replacement + parts[1][1:], parts[2]}, ":")
}

func f7pValidFields() map[string]any {
	return map[string]any{
		f7pSalesBox:  "250000.00",
		f7pOutputBox: "25000.00",
		f7pNetBox:    "15000.00",
	}
}

func f7pSnapshot(t *testing.T, st *store.Store) string {
	t.Helper()
	var snapshot string
	if err := st.QueryRow(t.Context(),
		`SELECT
		   COALESCE((SELECT string_agg(to_jsonb(d)::text, ',' ORDER BY d.reference)
		             FROM paper_document d), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(p)::text, ',' ORDER BY p.reference)
		             FROM prepopulated_return p), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(pe)::text, ',' ORDER BY pe.subject, pe.print_no)
		             FROM print_event pe), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(r)::text, ',' ORDER BY r.reference)
		             FROM filing_receipt r), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(o)::text, ',' ORDER BY o.reference)
		             FROM obligation o), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(oh)::text, ',' ORDER BY oh.id)
		             FROM obligation_history oh), '') || '|' ||
		   COALESCE((SELECT string_agg(event_id || ':' || event_type, ',' ORDER BY event_id)
		             FROM outbox), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(b)::text, ',' ORDER BY b.reference)
		             FROM paper_barcode_decoding b), '')`).Scan(&snapshot); err != nil {
		t.Fatalf("read F7p snapshot: %v", err)
	}
	return snapshot
}

func f7pAssertSnapshot(t *testing.T, st *store.Store, before, what string) {
	t.Helper()
	if got := f7pSnapshot(t, st); got != before {
		t.Fatalf("%s changed state: before=%s after=%s", what, before, got)
	}
}

func f7pIssuedPrepopulated(t *testing.T, env *f7bEnv) PrepopulatedReturnView {
	t.Helper()
	created := f7oDecodeCreated(t, f7oPost(t, env.handler, f7bIntake(),
		f7oCreatePath("ob-1"), "", ""))
	f7oDecodePrint(t, f7oPost(t, env.handler, f7bIntake(),
		f7oPrintPath(created.Reference), "", ""))
	return created
}

func TestF7pDecodesPrepopulatedTokenAndFillsReceiptDetails(t *testing.T) {
	t.Parallel()
	env := newF7bEnv(t, nil)
	tin := f7bValidTIN(t, env.pack)
	f7bSeedOpen(t, env, tin)
	created := f7oDecodeCreated(t, f7oPost(t, env.handler, f7bIntake(),
		f7oCreatePath("ob-1"), "", ""))

	beforeCreated := f7pSnapshot(t, env.st)
	f7bAssertProblem(t, f7pPost(t, env.handler, f7bIntake(),
		f7pBody(t, created.BarcodeToken, "")), http.StatusUnprocessableEntity,
		pointerPayload, reasonBarcodeUnknown)
	f7pAssertSnapshot(t, env.st, beforeCreated, "token before first print")

	f7oDecodePrint(t, f7oPost(t, env.handler, f7bIntake(),
		f7oPrintPath(created.Reference), "", ""))
	view := f7pDecode(t, f7pPost(t, env.handler, f7bIntake(),
		f7pBody(t, created.BarcodeToken, "")))
	f7pAssertTokenView(t, view, created, tin)
	f7pAssertStoredTokenDecode(t, env.st, view, created, tin)

	beforeSecond := f7pSnapshot(t, env.st)
	f7bAssertProblem(t, f7pPost(t, env.handler, f7bIntake(),
		f7pBody(t, created.BarcodeToken, "")), http.StatusConflict,
		pointerPayload, "invalid_state")
	f7pAssertSnapshot(t, env.st, beforeSecond, "second token scan")
}

func f7pAssertTokenView(t *testing.T, view BarcodeDecodingView,
	created PrepopulatedReturnView, tin string,
) {
	t.Helper()
	if !strings.HasPrefix(view.Reference, barcodeDecodeReferencePrefix) ||
		view.Kind != BarcodeKindToken || view.TaxpayerReference != "taxpayer-"+tin ||
		view.TIN != tin || view.RegistrationReference != "typereg-1" ||
		view.Obligation != "ob-1" || view.ReturnType != "vat_monthly" ||
		view.PeriodStart != "2026-12-01" || view.PeriodEnd != "2027-01-01" ||
		view.Office != "A" || view.CaptureMode != countrypack.CaptureModeDouble ||
		view.PrepopulatedReturn != created.Reference || view.Document != "" ||
		len(view.Content.Fields) != 0 {
		t.Fatalf("token decoding = %+v", view)
	}
}

func f7pAssertStoredTokenDecode(t *testing.T, st *store.Store, view BarcodeDecodingView,
	created PrepopulatedReturnView, tin string,
) {
	t.Helper()
	var kind, token, prepopulated, obligation, taxReference, returnType string
	var document *string
	var content string
	var decodedAt time.Time
	if err := st.QueryRow(t.Context(),
		`SELECT kind, token, prepopulated_return, document, obligation,
		        taxpayer_reference, return_type, content::text, decoded_at
		 FROM paper_barcode_decoding WHERE reference = $1`, view.Reference).
		Scan(&kind, &token, &prepopulated, &document, &obligation, &taxReference,
			&returnType, &content, &decodedAt); err != nil {
		t.Fatalf("read stored token decoding: %v", err)
	}
	if kind != BarcodeKindToken || token != created.BarcodeToken ||
		prepopulated != created.Reference || document != nil ||
		obligation != "ob-1" || taxReference != "taxpayer-"+tin ||
		returnType != "vat_monthly" || content != "{}" ||
		!decodedAt.Equal(f7bInstant) {
		t.Fatalf("stored token decoding = %s/%s/%s/%v/%s/%s/%s/%s/%s",
			kind, token, prepopulated, document, obligation, taxReference,
			returnType, content, decodedAt)
	}
}

func TestF7pTokenMovesReceivedBarcodeDocumentToCapture(t *testing.T) {
	t.Parallel()
	env := newF7bEnv(t, f7ePackWithCaptureMode(t, countrypack.CaptureModeBarcode))
	tin := f7bValidTIN(t, env.pack)
	f7bSeedOpen(t, env, tin)
	created := f7pIssuedPrepopulated(t, env)
	document := f7bDecodeDocument(t, f7bPost(t, env.handler, f7bIntake(),
		f7bValidBody(t, tin), "f7p-token-doc"), http.StatusCreated)

	view := f7pDecode(t, f7pPost(t, env.handler, f7bIntake(),
		f7pBody(t, created.BarcodeToken, document.Reference)))
	if view.Document != document.Reference || view.CaptureMode != countrypack.CaptureModeBarcode {
		t.Fatalf("token decode document/capture mode = %q/%q",
			view.Document, view.CaptureMode)
	}
	f7pAssertDocumentInCapture(t, env, document.Reference, created.BarcodeToken)
}

func f7pAssertDocumentInCapture(t *testing.T, env *f7bEnv, ref, token string) {
	t.Helper()
	var state, barcodeToken string
	var revision int
	if err := env.st.QueryRow(t.Context(),
		`SELECT state, barcode_token, revision FROM paper_document WHERE reference = $1`,
		ref).Scan(&state, &barcodeToken, &revision); err != nil {
		t.Fatalf("read captured document: %v", err)
	}
	if state != DocumentStateInCapture || barcodeToken != token || revision != 2 {
		t.Fatalf("document %s = %s/%q rev %d, want in_capture/%q rev 2",
			ref, state, barcodeToken, revision, token)
	}
}

func TestF7pFullPayloadChecksContentAndBecomesSingleCapturePass(t *testing.T) {
	t.Parallel()
	env := newF7bEnv(t, f7ePackWithCaptureMode(t, countrypack.CaptureModeBarcode))
	tin := f7bValidTIN(t, env.pack)
	f7bSeedOpen(t, env, tin)
	document := f7bDecodeDocument(t, f7bPost(t, env.handler, f7bIntake(),
		f7bValidBody(t, tin), "f7p-full-doc"), http.StatusCreated)
	payload := f7pPayload(t, tin, f7pValidFields())

	view := f7pDecode(t, f7pPost(t, env.handler, f7bIntake(), f7pBody(t, payload, "")))
	f7pAssertPayloadView(t, view, document, tin)
	f7pAssertDocumentInCapture(t, env, document.Reference, payload)
	f7pAssertStoredPayloadDecode(t, env.st, view, document, tin)

	before := f7pSnapshot(t, env.st)
	f7bAssertProblem(t, f7pPost(t, env.handler, f7bIntake(), f7pBody(t, payload, "")),
		http.StatusConflict, pointerPayload, "invalid_state")
	f7pAssertSnapshot(t, env.st, before, "second full payload scan")

	other := f7pPayload(t, tin, map[string]any{f7pSalesBox: "100000.00"})
	f7bAssertProblem(t, f7pPost(t, env.handler, f7bIntake(),
		f7pBody(t, other, document.Reference)), http.StatusConflict,
		pointerDocument, "invalid_state")
	f7pAssertSnapshot(t, env.st, before, "full payload for document already in capture")
}

func f7pAssertPayloadView(t *testing.T, view BarcodeDecodingView, document DocumentView, tin string) {
	t.Helper()
	if view.Kind != BarcodeKindPayload || view.TaxpayerReference != "taxpayer-"+tin ||
		view.TIN != tin || view.RegistrationReference != "typereg-1" ||
		view.Obligation != "ob-1" || view.ReturnType != "vat_monthly" ||
		view.PeriodStart != "2026-12-01" || view.PeriodEnd != "2027-01-01" ||
		view.Office != "A" || view.CaptureMode != countrypack.CaptureModeBarcode ||
		view.PrepopulatedReturn != "" || view.Document != document.Reference {
		t.Fatalf("payload decoding = %+v", view)
	}
	for _, field := range []string{f7pSalesBox, f7pOutputBox, f7pNetBox} {
		want := `"` + f7pValidFields()[field].(string) + `"`
		if string(view.Content.Fields[field]) != want {
			t.Fatalf("decoded field %s = %s, want %s",
				field, view.Content.Fields[field], want)
		}
	}
	if len(view.Content.Fields) != 3 {
		t.Fatalf("decoded content fields = %d, want 3", len(view.Content.Fields))
	}
}

func f7pAssertStoredPayloadDecode(t *testing.T, st *store.Store,
	view BarcodeDecodingView, document DocumentView, tin string,
) {
	t.Helper()
	var kind, obligation, taxReference, documentRef, content string
	var prepopulated *string
	if err := st.QueryRow(t.Context(),
		`SELECT kind, obligation, taxpayer_reference, document, prepopulated_return,
		        content->>'`+f7pSalesBox+`'
		 FROM paper_barcode_decoding WHERE reference = $1`, view.Reference).
		Scan(&kind, &obligation, &taxReference, &documentRef, &prepopulated, &content); err != nil {
		t.Fatalf("read stored payload decoding: %v", err)
	}
	if kind != BarcodeKindPayload || obligation != "ob-1" ||
		taxReference != "taxpayer-"+tin || documentRef != document.Reference ||
		prepopulated != nil || content != "250000.00" {
		t.Fatalf("stored payload decoding = %s/%s/%s/%s/%v/%s",
			kind, obligation, taxReference, documentRef, prepopulated, content)
	}
}

func TestF7pRefusesBadChecksumUnknownTokenAndInvalidContentWithNoWrites(t *testing.T) {
	t.Parallel()
	env := newF7bEnv(t, f7ePackWithCaptureMode(t, countrypack.CaptureModeBarcode))
	tin := f7bValidTIN(t, env.pack)
	f7bSeedOpen(t, env, tin)
	before := f7pSnapshot(t, env.st)

	for _, tc := range []f7pDecodeCase{
		{name: "empty payload", payload: "", reason: reasonBarcodeUnreadable},
		{name: "gibberish", payload: "not-a-barcode", reason: reasonBarcodeUnreadable},
		{name: "malformed token", payload: "barcode-", reason: reasonBarcodeUnreadable},
		{name: "truncated payload", payload: "cvf1:bad", reason: reasonBarcodeUnreadable},
		{name: "bad checksum", payload: f7pBadChecksumPayload(t, tin),
			reason: reasonBarcodeUnreadable},
		{name: "unknown token", payload: f7pTokenExample, reason: reasonBarcodeUnknown},
		{name: "unknown payload taxpayer",
			payload: f7pPayload(t, f7pUnknownTIN(t, env.pack), f7pValidFields()),
			reason:  reasonBarcodeUnknown},
	} {
		f7pAssertDecodeFailure(t, env, before, tc)
	}
}

func TestF7pFullPayloadRefusedForNonBarcodeReturnType(t *testing.T) {
	t.Parallel()
	env := newF7bEnv(t, nil)
	tin := f7bValidTIN(t, env.pack)
	f7bSeedOpen(t, env, tin)
	before := f7pSnapshot(t, env.st)
	f7pAssertDecodeFailure(t, env, before, f7pDecodeCase{
		name: "non-barcode return type", payload: f7pPayload(t, tin, f7pValidFields()),
		reason: reasonBarcodeUnreadable,
	})
}

type f7pDecodeCase struct {
	name     string
	payload  string
	document string
	status   int
	reason   string
}

func f7pAssertDecodeFailure(t *testing.T, env *f7bEnv, before string,
	tc f7pDecodeCase,
) {
	t.Helper()
	status := tc.status
	if status == 0 {
		status = http.StatusUnprocessableEntity
	}
	rec := f7pPost(t, env.handler, f7bIntake(), f7pBody(t, tc.payload, tc.document))
	pointer := ""
	switch status {
	case http.StatusUnprocessableEntity:
		pointer = pointerPayload
	case http.StatusConflict:
		pointer = pointerDocument
	}
	f7bAssertProblem(t, rec, status, pointer, tc.reason)
	f7pAssertSnapshot(t, env.st, before, tc.name)
}

func TestF7pRefusesInvalidContentExplicitDocumentAndUnauthorizedCallers(t *testing.T) {
	t.Parallel()
	env := newF7bEnv(t, f7ePackWithCaptureMode(t, countrypack.CaptureModeBarcode))
	tin := f7bValidTIN(t, env.pack)
	f7bSeedOpen(t, env, tin)
	created := f7pIssuedPrepopulated(t, env)
	document := f7bDecodeDocument(t, f7bPost(t, env.handler, f7bIntake(),
		f7bValidBody(t, tin), "f7p-refusal-doc"), http.StatusCreated)
	before := f7pSnapshot(t, env.st)
	invalid := f7pPayload(t, tin, map[string]any{"unknown_box": "x"})
	rec := f7pPost(t, env.handler, f7bIntake(), f7pBody(t, invalid, document.Reference))
	f7bAssertProblem(t, rec, http.StatusUnprocessableEntity, "/fields/unknown_box", "unknown_field")
	f7pAssertSnapshot(t, env.st, before, "invalid barcode content")

	f7pAssertDecodeFailure(t, env, before, f7pDecodeCase{
		name: "missing explicit document", payload: f7pPayload(t, tin, f7pValidFields()),
		document: "paper-missing", status: http.StatusNotFound,
	})
	beforeAuth := f7pSnapshot(t, env.st)
	for _, tc := range []f7pTokenRefusal{
		{name: "applicant", actor: f7bApplicant(), status: http.StatusForbidden,
			pointer: "/roles", reason: "role_missing", token: created.BarcodeToken},
		{name: "office B", actor: f7bIntakeOfficeB(), status: http.StatusForbidden,
			pointer: "/office", reason: "office_scope", token: created.BarcodeToken},
	} {
		f7pAssertTokenRefusal(t, env, beforeAuth, tc)
	}
	rec = f7pPostNoPrincipal(t, env.handler, f7pBody(t, created.BarcodeToken, ""))
	f7bAssertProblem(t, rec, http.StatusUnauthorized, "", "")
	f7pAssertSnapshot(t, env.st, beforeAuth, "decode without principal")
	rec = f7pPost(t, env.handler, f7bIntake(), "{")
	f7bAssertProblem(t, rec, http.StatusBadRequest, "", "")
	f7pAssertSnapshot(t, env.st, beforeAuth, "malformed decode body")
	rec = f7bRequest(t, env.handler, f7bIntake(), http.MethodGet, BarcodeDecodingPath)
	f7bAssertProblem(t, rec, http.StatusMethodNotAllowed, "", "")
	f7pAssertSnapshot(t, env.st, beforeAuth, "wrong decode method")
}

type f7pTokenRefusal struct {
	name    string
	actor   auth.Principal
	status  int
	pointer string
	reason  string
	token   string
}

func f7pAssertTokenRefusal(t *testing.T, env *f7bEnv, before string,
	tc f7pTokenRefusal,
) {
	t.Helper()
	rec := f7pPost(t, env.handler, tc.actor, f7pBody(t, tc.token, ""))
	f7bAssertProblem(t, rec, tc.status, tc.pointer, tc.reason)
	f7pAssertSnapshot(t, env.st, before, tc.name)
}

func TestF7pExplicitDocumentRefusalsAndServiceUnavailable(t *testing.T) {
	t.Parallel()
	env := newF7bEnv(t, nil)
	tin := f7bValidTIN(t, env.pack)
	f7bSeedOpen(t, env, tin)
	created := f7pIssuedPrepopulated(t, env)
	document := f7bDecodeDocument(t, f7bPost(t, env.handler, f7bIntake(),
		f7bValidBody(t, tin), "f7p-wrong-mode"), http.StatusCreated)
	before := f7pSnapshot(t, env.st)
	f7bAssertProblem(t, f7pPost(t, env.handler, f7bIntake(),
		f7pBody(t, created.BarcodeToken, document.Reference)), http.StatusConflict,
		pointerDocument, "invalid_state")
	f7pAssertSnapshot(t, env.st, before, "explicit document in non-barcode mode")

	var nilService *Service
	if _, err := nilService.DecodeBarcode(t.Context(), f7bIntake(),
		BarcodeDecodingInput{Payload: created.BarcodeToken}); err == nil {
		t.Fatal("nil service DecodeBarcode succeeded")
	}
	service := NewService(nil, f7bPack(t), nil)
	if _, err := service.DecodeBarcode(t.Context(), f7bIntake(),
		BarcodeDecodingInput{Payload: created.BarcodeToken}); err == nil {
		t.Fatal("unavailable store DecodeBarcode succeeded")
	}
}

func TestF7pDatabaseRulesRefuseDuplicateDecodeAndUnknownKind(t *testing.T) {
	t.Parallel()
	env := newF7bEnv(t, nil)
	tin := f7bValidTIN(t, env.pack)
	f7bSeedOpen(t, env, tin)
	created := f7pIssuedPrepopulated(t, env)
	f7pDecode(t, f7pPost(t, env.handler, f7bIntake(),
		f7pBody(t, created.BarcodeToken, "")))

	insert := func(ref, kind, digest, token string) error {
		_, err := env.st.Exec(t.Context(),
			`INSERT INTO paper_barcode_decoding
			 (reference, payload_digest, kind, token, registration_reference,
			  obligation, taxpayer_reference, tin, return_type, period_start,
			  period_end, office, capture_mode, content, decoded_by, decoded_at)
			 VALUES ($1, $2, $3, $4, 'typereg-1', 'ob-1', $5, $6, 'vat_monthly',
			         '2026-12-01', '2027-01-01', 'A', 'double', '{}'::jsonb,
			         'principal-intake-a', $7)`,
			ref, digest, kind, token, "taxpayer-"+tin, tin, f7bInstant)
		return err
	}
	digest := sha256Hex([]byte(created.BarcodeToken))
	if err := insert("decode-dup", "token", digest, "barcode-second"); err == nil {
		t.Fatal("duplicate barcode payload digest succeeded")
	}
	if err := insert("decode-wrong-kind", "unknown", sha256Hex([]byte("barcode-hit")),
		"barcode-hit"); err == nil {
		t.Fatal("unknown barcode kind succeeded")
	}
}
