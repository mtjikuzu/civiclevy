package paper

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	f7cAuditedStatements = "AUDITED_STATEMENTS"
	f7cTaxCalculation    = "TAX_CALCULATION"
)

var f7cDigest = strings.Repeat("a", 64)

func f7cPack(t *testing.T, mode string, attachments ...string) *countrypack.Pack {
	t.Helper()
	base := f7bPack(t)
	copied := *base
	copied.Filing = base.Filing
	copied.Filing.Definitions = append([]countrypack.ReturnDefinition(nil),
		base.Filing.Definitions...)
	for i := range copied.Filing.Definitions {
		def := copied.Filing.Definitions[i]
		if def.ReturnType != "income_annual" {
			continue
		}
		def.Attachments = nil
		for _, code := range attachments {
			def.Attachments = append(def.Attachments, code)
		}
		copied.Filing.Definitions[i] = def
	}
	copied.Filing.Paper.IncompleteAttachments = mode
	return &copied
}

func f7cSeedIncome(t *testing.T, env *f7bEnv) string {
	t.Helper()
	tin := f7bValidTIN(t, env.pack)
	_, err := env.st.Exec(t.Context(),
		`INSERT INTO registration_view
		 (registration_reference, taxpayer_reference, tin, tax_type, office, segment,
		  owner_principal, parent_state, state, effective_start, frequency,
		  fiscal_year_end, view_state, revision)
		 VALUES ($1, $2, $3, 'income_tax', 'A', 'small', 'principal-owner',
		         'active', 'active', '2026-01-01', 'annual', '12-31', $4, 1)`,
		"typereg-income", "taxpayer-"+tin, tin, filing.ViewReady)
	if err != nil {
		t.Fatalf("insert income registration view: %v", err)
	}
	_, err = env.st.Exec(t.Context(),
		`INSERT INTO obligation
		 (reference, registration_reference, return_type, period_start, period_end,
		  opens_on, statutory_due_date, effective_due_date, state, revision)
		 VALUES ('ob-income', 'typereg-income', 'income_annual', '2026-01-01',
		         '2027-01-01', '2027-01-01', '2027-06-30', '2027-06-30', 'open', 1)`)
	if err != nil {
		t.Fatalf("insert income obligation: %v", err)
	}
	return tin
}

func f7cBody(t *testing.T, tin string, attachments any) string {
	t.Helper()
	body := map[string]any{
		"tin": tin, "return_type": "income_annual", "period_start": "2026-01-01",
		"stamp_date": f7bStampDate, "office": "A",
	}
	if attachments != nil {
		body["attachments"] = attachments
	}
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode paper receipt body: %v", err)
	}
	return string(data)
}

func f7cAttachment(code, evidenceRef, digest string) map[string]any {
	return map[string]any{
		"code": code, "evidence_reference": evidenceRef, "digest": digest,
	}
}

func f7cSnapshot(t *testing.T, st *store.Store) string {
	t.Helper()
	base := f7bSnapshot(t, st)
	var attachments string
	if err := st.QueryRow(t.Context(),
		`SELECT COALESCE(string_agg(to_jsonb(a)::text, ',' ORDER BY
		            a.paper_document, a.checklist_code), '')
		 FROM return_attachment a`).Scan(&attachments); err != nil {
		t.Fatalf("read F7c attachment snapshot: %v", err)
	}
	return base + "|" + attachments
}

func TestF7cRefusePackRejectsMissingAttachmentAndStoresNothing(t *testing.T) {
	t.Parallel()
	pack := f7cPack(t, countrypack.IncompleteAttachmentsRefuse,
		f7cAuditedStatements, f7cTaxCalculation)
	env := newF7bEnv(t, pack)
	tin := f7cSeedIncome(t, env)
	before := f7cSnapshot(t, env.st)

	for index, attachments := range []any{nil, []any{}} {
		f7cAssertMissingAttachmentRefusal(t, env, tin, before, index, attachments)
	}
	f7cAssertNoStoredReceiptRows(t, env)
	f7cAssertObligationState(t, env, filing.ObligationOpen)
}

func f7cAssertMissingAttachmentRefusal(t *testing.T, env *f7bEnv, tin, before string,
	index int, attachments any,
) {
	t.Helper()
	rec := f7bPost(t, env.handler, f7bIntake(), f7cBody(t, tin, attachments),
		"f7c-refuse-"+string(rune('a'+index)))
	f7cAssertMissingAttachmentProblem(t, rec)
	if got := f7cSnapshot(t, env.st); got != before {
		t.Fatalf("refused receipt %d changed state: before=%s after=%s", index, before, got)
	}
}

func f7cAssertMissingAttachmentProblem(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("missing attachments status = %d; body=%s", rec.Code, rec.Body.String())
	}
	var problem struct {
		Errors []struct {
			Pointer string `json:"pointer"`
			Reason  string `json:"reason"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil {
		t.Fatalf("decode problem: %v; body=%s", err, rec.Body.String())
	}
	wantCodes := []string{f7cAuditedStatements, f7cTaxCalculation}
	if len(problem.Errors) != len(wantCodes) {
		t.Fatalf("errors = %+v, want %d", problem.Errors, len(wantCodes))
	}
	for index, code := range wantCodes {
		issue := problem.Errors[index]
		if issue.Pointer != "/attachments/"+code || issue.Reason != "attachment_missing" {
			t.Fatalf("issue %d = %+v, want /attachments/%s attachment_missing",
				index, issue, code)
		}
	}
}

func f7cAssertNoStoredReceiptRows(t *testing.T, env *f7bEnv) {
	t.Helper()
	var docs, attachments, receipts, events int
	if err := env.st.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM paper_document),
		(SELECT count(*) FROM return_attachment),
		(SELECT count(*) FROM filing_receipt),
		(SELECT count(*) FROM outbox)`).Scan(&docs, &attachments, &receipts, &events); err != nil {
		t.Fatalf("count stored rows after refusal: %v", err)
	}
	if docs != 0 || attachments != 0 || receipts != 0 || events != 0 {
		t.Fatalf("refused receipt stored docs=%d attachments=%d receipts=%d events=%d",
			docs, attachments, receipts, events)
	}
}

func f7cAssertObligationState(t *testing.T, env *f7bEnv, want string) {
	t.Helper()
	var state string
	if err := env.st.QueryRow(t.Context(),
		`SELECT state FROM obligation WHERE reference = 'ob-income'`).Scan(&state); err != nil {
		t.Fatalf("read obligation state: %v", err)
	}
	if state != want {
		t.Fatalf("obligation state = %q, want %q", state, want)
	}
}

func TestF7cRecordPackMarksDocumentIncompleteAndReceiptNamesMissing(t *testing.T) {
	t.Parallel()
	pack := f7cPack(t, countrypack.IncompleteAttachmentsRecord, f7cAuditedStatements)
	env := newF7bEnv(t, pack)
	tin := f7cSeedIncome(t, env)

	rec := f7bPost(t, env.handler, f7bIntake(), f7cBody(t, tin, nil), "f7c-record")
	view := f7bDecodeDocument(t, rec, http.StatusCreated)
	if view.State != DocumentStateInCapture || !view.Incomplete ||
		!reflect.DeepEqual(view.MissingAttachments, []string{f7cAuditedStatements}) ||
		len(view.Attachments) != 0 {
		t.Fatalf("incomplete document view = %+v", view)
	}
	if !view.Receipt.Incomplete ||
		!reflect.DeepEqual(view.Receipt.MissingAttachments, []string{f7cAuditedStatements}) {
		t.Fatalf("incomplete receipt = %+v", view.Receipt)
	}
	f7cAssertStoredIncomplete(t, env, view.Reference, true, []string{f7cAuditedStatements})
	read := f7bDecodeDocument(t, f7bGet(t, env.handler, f7bIntake(),
		http.MethodGet, view.Reference), http.StatusOK)
	if !read.Incomplete || !reflect.DeepEqual(read.MissingAttachments, view.MissingAttachments) ||
		!read.Receipt.Incomplete ||
		!reflect.DeepEqual(read.Receipt.MissingAttachments, view.Receipt.MissingAttachments) {
		t.Fatalf("read incomplete document = %+v", read)
	}
	f7cAssertReceiptEvent(t, env, view.Reference, true, []string{f7cAuditedStatements})
	f7cAssertObligationState(t, env, "filed")
}

func TestF7cRecordPackStoresProvidedAttachmentsAndListsMissing(t *testing.T) {
	t.Parallel()
	pack := f7cPack(t, countrypack.IncompleteAttachmentsRecord,
		f7cAuditedStatements, f7cTaxCalculation)
	env := newF7bEnv(t, pack)
	tin := f7cSeedIncome(t, env)
	body := f7cBody(t, tin, []any{
		f7cAttachment(f7cAuditedStatements, "EVID-001", f7cDigest),
	})
	view := f7bDecodeDocument(t, f7bPost(t, env.handler, f7bIntake(), body, "f7c-partial"),
		http.StatusCreated)
	if !view.Incomplete ||
		!reflect.DeepEqual(view.MissingAttachments, []string{f7cTaxCalculation}) ||
		!reflect.DeepEqual(view.Receipt.MissingAttachments, []string{f7cTaxCalculation}) {
		t.Fatalf("partial document = %+v", view)
	}
	wantAttachment := AttachmentView{
		Code: f7cAuditedStatements, EvidenceReference: "EVID-001",
		Digest: f7cDigest, RecordedBy: "principal-intake-a",
	}
	if !reflect.DeepEqual(view.Attachments, []AttachmentView{wantAttachment}) {
		t.Fatalf("recorded attachments = %+v, want %+v", view.Attachments, wantAttachment)
	}
	f7cAssertStoredIncomplete(t, env, view.Reference, true, []string{f7cTaxCalculation})
	f7cAssertStoredAttachment(t, env, view.Reference, wantAttachment)
	read := f7bDecodeDocument(t, f7bGet(t, env.handler, f7bIntake(),
		http.MethodGet, view.Reference), http.StatusOK)
	if !reflect.DeepEqual(read.Attachments, view.Attachments) ||
		!reflect.DeepEqual(read.MissingAttachments, view.MissingAttachments) {
		t.Fatalf("read partial document = %+v, want %+v", read, view)
	}
}

func TestF7cRefusePackRecordsCompleteAttachments(t *testing.T) {
	t.Parallel()
	pack := f7cPack(t, countrypack.IncompleteAttachmentsRefuse, f7cAuditedStatements)
	env := newF7bEnv(t, pack)
	tin := f7cSeedIncome(t, env)
	body := f7cBody(t, tin, []any{
		f7cAttachment(f7cAuditedStatements, "EVID-001", f7cDigest),
	})
	rec := f7bPost(t, env.handler, f7bIntake(), body, "f7c-complete")
	view := f7bDecodeDocument(t, rec, http.StatusCreated)
	if view.Incomplete || len(view.MissingAttachments) != 0 ||
		view.Receipt.Incomplete || len(view.Receipt.MissingAttachments) != 0 {
		t.Fatalf("complete document = %+v", view)
	}
	want := AttachmentView{
		Code: f7cAuditedStatements, EvidenceReference: "EVID-001",
		Digest: f7cDigest, RecordedBy: "principal-intake-a",
	}
	if !reflect.DeepEqual(view.Attachments, []AttachmentView{want}) {
		t.Fatalf("complete attachments = %+v, want %+v", view.Attachments, want)
	}
	f7cAssertStoredIncomplete(t, env, view.Reference, false, nil)
	f7cAssertStoredAttachment(t, env, view.Reference, want)
	f7cAssertReceiptEvent(t, env, view.Reference, false, nil)
}

func f7cAssertStoredIncomplete(t *testing.T, env *f7bEnv, doc string,
	wantIncomplete bool, wantMissing []string,
) {
	t.Helper()
	var incomplete bool
	var missing []string
	if err := env.st.QueryRow(t.Context(),
		`SELECT incomplete, missing_attachments FROM paper_document WHERE reference = $1`,
		doc).Scan(&incomplete, &missing); err != nil {
		t.Fatalf("read stored paper document %s: %v", doc, err)
	}
	if missing == nil {
		missing = []string{}
	}
	if incomplete != wantIncomplete || !reflect.DeepEqual(missing, nonNilStrings(wantMissing)) {
		t.Fatalf("stored document incomplete=%v missing=%v, want %v/%v",
			incomplete, missing, wantIncomplete, wantMissing)
	}
}

func nonNilStrings(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

func f7cAssertStoredAttachment(t *testing.T, env *f7bEnv, doc string,
	want AttachmentView,
) {
	t.Helper()
	var got AttachmentView
	if err := env.st.QueryRow(t.Context(),
		`SELECT checklist_code, evidence_reference, digest, recorded_by
		 FROM return_attachment WHERE paper_document = $1 AND checklist_code = $2`,
		doc, want.Code).Scan(&got.Code, &got.EvidenceReference, &got.Digest,
		&got.RecordedBy); err != nil {
		t.Fatalf("read stored attachment %s: %v", want.Code, err)
	}
	if got != want {
		t.Fatalf("stored attachment = %+v, want %+v", got, want)
	}
	var linkedReturn *string
	var versionNo *int
	if err := env.st.QueryRow(t.Context(),
		`SELECT "return", version_no FROM return_attachment
		 WHERE paper_document = $1 AND checklist_code = $2`,
		doc, want.Code).Scan(&linkedReturn, &versionNo); err != nil {
		t.Fatalf("read attachment return link: %v", err)
	}
	if linkedReturn != nil || versionNo != nil {
		t.Fatalf("counter attachment link = %v/%v, want null until capture", linkedReturn, versionNo)
	}
}

func f7cAssertReceiptEvent(t *testing.T, env *f7bEnv, doc string,
	wantIncomplete bool, wantMissing []string,
) {
	t.Helper()
	var raw []byte
	if err := env.st.QueryRow(t.Context(),
		`SELECT data FROM outbox WHERE event_id = $1`,
		"filing-fact-of-filing-receipt:"+doc).Scan(&raw); err != nil {
		t.Fatalf("read receipt event: %v", err)
	}
	var payload filing.FactOfFilingReceiptPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode receipt event: %v", err)
	}
	if payload.Incomplete != wantIncomplete ||
		!reflect.DeepEqual(nonNilStrings(payload.MissingAttachments), nonNilStrings(wantMissing)) {
		t.Fatalf("receipt event incomplete=%v missing=%v, want %v/%v",
			payload.Incomplete, payload.MissingAttachments, wantIncomplete, wantMissing)
	}
}

func TestF7cAttachmentValidationRefusalsLeaveStateUnchanged(t *testing.T) {
	t.Parallel()
	pack := f7cPack(t, countrypack.IncompleteAttachmentsRefuse, f7cAuditedStatements)
	env := newF7bEnv(t, pack)
	tin := f7cSeedIncome(t, env)
	before := f7cSnapshot(t, env.st)
	cases := []struct {
		name        string
		code        string
		attachments any
		pointer     string
		reason      string
	}{
		{"malformed digest", "f7c-bad-digest",
			[]any{f7cAttachment(f7cAuditedStatements, "EVID-001", "ABC")},
			"/attachments/" + f7cAuditedStatements + "/digest", "invalid_format"},
		{"blank evidence reference", "f7c-blank-evidence",
			[]any{f7cAttachment(f7cAuditedStatements, " ", f7cDigest)},
			"/attachments/" + f7cAuditedStatements + "/evidence_reference", "required"},
		{"blank digest", "f7c-blank-digest",
			[]any{f7cAttachment(f7cAuditedStatements, "EVID-001", "")},
			"/attachments/" + f7cAuditedStatements + "/digest", "required"},
		{"unknown attachment", "f7c-unknown",
			[]any{f7cAttachment("OTHER_DOCUMENT", "EVID-001", f7cDigest)},
			"/attachments/OTHER_DOCUMENT", "not_allowed"},
		{"duplicate attachment", "f7c-duplicate",
			[]any{
				f7cAttachment(f7cAuditedStatements, "EVID-001", f7cDigest),
				f7cAttachment(f7cAuditedStatements, "EVID-002", f7cDigest),
			},
			"/attachments/" + f7cAuditedStatements, "mismatch"},
		{"blank code", "f7c-blank-code",
			[]any{f7cAttachment(" ", "EVID-001", f7cDigest)},
			"/attachments", "required"},
	}
	for _, tc := range cases {
		rec := f7bPost(t, env.handler, f7bIntake(), f7cBody(t, tin, tc.attachments), tc.code)
		f7bAssertProblem(t, rec, http.StatusUnprocessableEntity, tc.pointer, tc.reason)
		if got := f7cSnapshot(t, env.st); got != before {
			t.Fatalf("%s changed state: before=%s after=%s", tc.name, before, got)
		}
	}
	malformed := f7bPost(t, env.handler, f7bIntake(),
		f7cBody(t, tin, []any{map[string]any{"code": f7cAuditedStatements,
			"evidence_reference": "EVID-001", "digest": 12}}), "f7c-malformed-json")
	f7bAssertProblem(t, malformed, http.StatusBadRequest, "", "")
	if got := f7cSnapshot(t, env.st); got != before {
		t.Fatalf("malformed attachment JSON changed state: before=%s after=%s", before, got)
	}
}

func TestF7cAttachmentListDecoding(t *testing.T) {
	t.Parallel()
	var list AttachmentList
	if err := json.Unmarshal([]byte(`[
		{"code":"A","evidence_reference":"E1","digest":"d1"},
		{"checklist_code":"B","evidence_reference":"E2","digest":"d2"}
	]`), &list); err != nil {
		t.Fatalf("decode attachment array: %v", err)
	}
	if len(list) != 2 || list[0].Code != "A" || list[1].Code != "B" {
		t.Fatalf("decoded array list = %+v", list)
	}
	var mapped AttachmentList
	if err := json.Unmarshal([]byte(`{"C":{"evidence_reference":"E3","digest":"d3"}}`),
		&mapped); err != nil {
		t.Fatalf("decode attachment map: %v", err)
	}
	if len(mapped) != 1 || mapped[0].Code != "C" || mapped[0].EvidenceReference != "E3" {
		t.Fatalf("decoded map list = %+v", mapped)
	}
	var empty AttachmentList
	if err := json.Unmarshal([]byte("null"), &empty); err != nil || empty != nil {
		t.Fatalf("decode null list = %+v, %v", empty, err)
	}
	for _, raw := range []string{`"bad"`, `{"C":{"digest":4}}`, `{"A":"bad"}`, `[1]`} {
		var bad AttachmentList
		if err := json.Unmarshal([]byte(raw), &bad); err == nil {
			t.Fatalf("decoded invalid attachment list %s = %+v", raw, bad)
		}
	}
}
