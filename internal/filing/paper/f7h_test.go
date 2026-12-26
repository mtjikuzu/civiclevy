package paper

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/filing/canon"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	f7hRegistration = "typereg-f7g"
	f7hReturnType   = "vat_monthly"
	f7hDiscardPath  = "/api/v1/paper-documents/%s/discard"
)

func f7hSentBatch(t *testing.T) *f7gFixture {
	t.Helper()
	f := f7gPreparedBatch(t)
	f7fDecodeBatch(t, f7gMove(t, f, f7fDispatch("A"), f7gActionDispatch,
		f7gCountBody(f7gBatchCount)))
	return f
}

func f7hReceiptBody(count int, missing ...string) string {
	body := map[string]any{"physical_count": count}
	if len(missing) > 0 {
		body["missing_documents"] = missing
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		panic(err)
	}
	return string(encoded)
}

func f7hRepresentBody(t *testing.T, tin, periodStart, stampDate, office,
	document string,
) string {
	t.Helper()
	return f7hRepresentBodyWithType(t, tin, f7hReturnType, periodStart, stampDate,
		office, document)
}

func f7hRepresentBodyWithType(t *testing.T, tin, returnType, periodStart,
	stampDate, office, document string,
) string {
	t.Helper()
	encoded, err := json.Marshal(map[string]any{
		"tin": tin, "return_type": returnType, "period_start": periodStart,
		"stamp_date": stampDate, "office": office, "document": document,
	})
	if err != nil {
		t.Fatalf("encode represented paper receipt body: %v", err)
	}
	return string(encoded)
}

func f7hSnapshot(t *testing.T, st *store.Store) string {
	t.Helper()
	var extra string
	if err := st.QueryRow(t.Context(),
		`SELECT
		   COALESCE((SELECT last_value::text || ':' || is_called::text
		             FROM filing_notice_number_seq), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(tr)::text, ',' ORDER BY tr.reference)
		             FROM tax_return tr), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(rv)::text, ',' ORDER BY rv."return", rv.version_no)
		             FROM return_version rv), '')`).Scan(&extra); err != nil {
		t.Fatalf("read F7h snapshot: %v", err)
	}
	return f7fSnapshot(t, st) + "|" + extra
}

func f7hAssertRefusal(t *testing.T, env *f7bEnv, before string,
	rec *httptest.ResponseRecorder, status int, pointer, reason string,
) {
	t.Helper()
	f7bAssertProblem(t, rec, status, pointer, reason)
	if got := f7hSnapshot(t, env.st); got != before {
		t.Fatalf("refusal changed F7h state: before=%s after=%s", before, got)
	}
}

func f7hDocumentState(t *testing.T, st *store.Store, ref string) (string, string, string, int) {
	t.Helper()
	var state, receipt, stampDate string
	var revision int
	if err := st.QueryRow(t.Context(),
		`SELECT state, receipt, stamp_date, revision
		 FROM paper_document WHERE reference = $1`, ref).
		Scan(&state, &receipt, &stampDate, &revision); err != nil {
		t.Fatalf("read paper document %s state: %v", ref, err)
	}
	return state, receipt, stampDate, revision
}

func f7hObligation(t *testing.T, st *store.Store, ref string) (string, string, int) {
	t.Helper()
	var state, firstFiledOn string
	var revision int
	if err := st.QueryRow(t.Context(),
		`SELECT state, first_filed_on, revision
		 FROM obligation WHERE reference = $1`, ref).
		Scan(&state, &firstFiledOn, &revision); err != nil {
		t.Fatalf("read obligation %s: %v", ref, err)
	}
	return state, firstFiledOn, revision
}

func f7hReceiptRow(t *testing.T, st *store.Store, ref string) (string, string) {
	t.Helper()
	var digest, serial string
	if err := st.QueryRow(t.Context(),
		`SELECT digest, serial FROM filing_receipt WHERE reference = $1`, ref).
		Scan(&digest, &serial); err != nil {
		t.Fatalf("read receipt row %s: %v", ref, err)
	}
	return digest, serial
}

func f7hDocumentPeriod(t *testing.T, st *store.Store, ref string) (string, string) {
	t.Helper()
	var periodStart, periodEnd string
	if err := st.QueryRow(t.Context(),
		`SELECT o.period_start, o.period_end
		 FROM paper_document d JOIN obligation o ON o.reference = d.obligation
		 WHERE d.reference = $1`, ref).Scan(&periodStart, &periodEnd); err != nil {
		t.Fatalf("read period for document %s: %v", ref, err)
	}
	return periodStart, periodEnd
}

func f7hSecondTIN(t *testing.T, pack *countrypack.Pack) string {
	t.Helper()
	first := f7bValidTIN(t, pack)
	for serial := int64(1); serial < 1000; serial++ {
		tin, skipped, err := pack.TINRule().Issue(serial)
		if err != nil {
			t.Fatalf("issue TIN for serial %d: %v", serial, err)
		}
		if !skipped && tin != "" && tin != first {
			return tin
		}
	}
	t.Fatal("no second issuable TIN below 1000")
	return ""
}

func f7hSeedStandingVersion(t *testing.T, st *store.Store, obligation string) {
	t.Helper()
	const returnRef = "return-f7h-standing"
	if _, err := st.Exec(t.Context(),
		`INSERT INTO tax_return
		 (reference, obligation, registration_reference, return_type,
		  standing_version, latest_version_no, revision)
		 VALUES ($1, $2, $3, $4, 1, 1, 1)`,
		returnRef, obligation, f7hRegistration, f7hReturnType); err != nil {
		t.Fatalf("insert standing tax return %s: %v", returnRef, err)
	}
	if _, err := st.Exec(t.Context(),
		`INSERT INTO return_version
		 ("return", version_no, kind, state, channel, definition_code,
		  definition_version, content, content_digest, submitted_by,
		  filed_at, filed_on)
		 VALUES ($1, 1, 'original', 'posted', 'api', 'vat_return', 1,
		         '{}'::jsonb, $2, 'principal-owner', $3, $4)`,
		returnRef, strings.Repeat("a", 64), f7bInstant, f7bStampDate); err != nil {
		t.Fatalf("insert standing return version %s: %v", returnRef, err)
	}
}

func TestF7hSplitsBatchWhenPaperReturnMissing(t *testing.T) {
	t.Parallel()
	f := f7hSentBatch(t)
	missing := f.batch.Documents[f7gBatchCount-1]

	rec := f7gMove(t, f, f7gSecondDispatchOfficer(), f7gActionReceipt,
		f7hReceiptBody(f7gBatchCount-1, missing.Reference))
	view := f7fDecodeBatch(t, rec)
	f7hAssertSplitBatchView(t, view, missing.Reference)
	f7hAssertMissingDocumentReadBack(t, f.env, missing)
	f7hAssertStoredSplit(t, f.env, f.batch.Reference, missing)
	f7hAssertMissingReturnNotice(t, f.env, missing, f7hRegistration)
	f7hAssertMissingObligationStaysFiled(t, f.env, missing.Obligation)

	afterSplit := f7hSnapshot(t, f.env.st)
	again := f7gMove(t, f, f7gSecondDispatchOfficer(), f7gActionReceipt,
		f7hReceiptBody(f7gBatchCount-1, missing.Reference))
	f7hAssertRefusal(t, f.env, afterSplit, again, http.StatusConflict,
		pointerBatchState, string(domain.ReasonInvalidState))
}

func f7hAssertSplitBatchView(t *testing.T, view BatchView, missingRef string) {
	t.Helper()
	if view.Office != "A" || view.ReturnType != f7hReturnType ||
		view.State != BatchStateReceived || view.SystemCount != f7gBatchCount ||
		view.SentCount != f7gBatchCount || view.SentBy != f7gDispatchA ||
		view.ReceivedCount != f7gBatchCount-1 ||
		view.ReceivedBy != f7gDispatchB || view.Revision != 4 ||
		len(view.Documents) != f7gBatchCount-1 {
		t.Fatalf("split batch view = %+v", view)
	}
	for _, document := range view.Documents {
		if document.Reference == missingRef {
			t.Fatalf("missing document %s still listed in batch", missingRef)
		}
		if document.State != documentStateBatched {
			t.Fatalf("proceeding document %s state = %q, want batched",
				document.Reference, document.State)
		}
	}
}

func f7hAssertMissingDocumentReadBack(t *testing.T, env *f7bEnv, missing BatchDocumentView) {
	t.Helper()
	read := f7bDecodeDocument(t, f7bGet(t, env.handler, f7bIntake(),
		http.MethodGet, missing.Reference), http.StatusOK)
	if read.State != DocumentStateMissing || read.Batch != "" ||
		read.Revision != 3 || read.StampDate != f7bStampDate ||
		read.Receipt.Reference != missing.Receipt {
		t.Fatalf("missing document = %+v, want missing with cleared batch", read)
	}
}

func f7hAssertStoredSplit(t *testing.T, env *f7bEnv, batchRef string,
	missing BatchDocumentView,
) {
	t.Helper()
	var isMissing, batched, inBatch, wrongState int
	if err := env.st.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM paper_document WHERE reference = $1 AND state = 'missing' AND batch = ''),
		(SELECT count(*) FROM paper_document WHERE batch = $2 AND state = 'batched'),
		(SELECT count(*) FROM paper_document WHERE batch = $2),
		(SELECT count(*) FROM paper_document WHERE state IN ('received', 'in_capture', 'missing'))`,
		missing.Reference, batchRef).Scan(&isMissing, &batched, &inBatch, &wrongState); err != nil {
		t.Fatalf("read split document counts: %v", err)
	}
	if isMissing != 1 || batched != f7gBatchCount-1 || inBatch != f7gBatchCount-1 ||
		wrongState != 1 {
		t.Fatalf("split counts = missing %d batched %d inBatch %d other %d",
			isMissing, batched, inBatch, wrongState)
	}
	var state string
	var system, sent, received, revision int
	if err := env.st.QueryRow(t.Context(),
		`SELECT state, system_count, sent_count, received_count, revision
		 FROM paper_batch WHERE reference = $1`, batchRef).
		Scan(&state, &system, &sent, &received, &revision); err != nil {
		t.Fatalf("read split batch row: %v", err)
	}
	if state != BatchStateReceived || system != f7gBatchCount ||
		sent != f7gBatchCount || received != f7gBatchCount-1 || revision != 4 {
		t.Fatalf("split batch row = %s/%d/%d/%d/%d",
			state, system, sent, received, revision)
	}
}

func f7hAssertMissingReturnNotice(t *testing.T, env *f7bEnv,
	missing BatchDocumentView, registration string,
) {
	t.Helper()
	periodStart, periodEnd := f7hDocumentPeriod(t, env.st, missing.Reference)
	var total, notices, receipts int
	if err := env.st.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM outbox),
		(SELECT count(*) FROM outbox WHERE event_type = $1),
		(SELECT count(*) FROM outbox WHERE event_type = $2)`,
		filing.EventType(filing.ActionFilingMissingReturnNotice),
		filing.EventType(filing.ActionFilingFactOfFilingReceipt)).
		Scan(&total, &notices, &receipts); err != nil {
		t.Fatalf("read F7h outbox counts: %v", err)
	}
	if total != f7gBatchCount+1 || notices != 1 || receipts != f7gBatchCount {
		t.Fatalf("outbox counts = total %d notices %d receipts %d",
			total, notices, receipts)
	}
	var raw []byte
	var eventID, subject, eventType string
	var revision, sequence int
	var eventTime time.Time
	if err := env.st.QueryRow(t.Context(),
		`SELECT event_id, event_type, subject, revision, sequence, event_time, data
		 FROM outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionFilingMissingReturnNotice)).
		Scan(&eventID, &eventType, &subject, &revision, &sequence,
			&eventTime, &raw); err != nil {
		t.Fatalf("read missing return notice event: %v", err)
	}
	if eventID != "filing-missing-return-notice:"+missing.Reference+":r3" ||
		eventType != "io.civiclevy.filing.filing_missing_return_notice" ||
		subject != registration || revision != 1 || sequence != f7gBatchCount+1 {
		t.Fatalf("missing notice envelope = id=%s type=%s subject=%s rev=%d seq=%d",
			eventID, eventType, subject, revision, sequence)
	}
	wantedTime := f7bInstant.Add(19 * time.Minute)
	if !eventTime.Equal(wantedTime) {
		t.Fatalf("missing notice time = %s, want %s", eventTime, wantedTime)
	}
	var payload filing.MissingReturnNoticePayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode missing return notice payload: %v", err)
	}
	tin := f7bValidTIN(t, env.pack)
	if payload.NoticeNumber != "notice-000001" ||
		payload.TaxpayerReference != "taxpayer-"+tin ||
		payload.RegistrationReference != registration ||
		payload.Obligation != missing.Obligation || payload.ReturnType != f7hReturnType ||
		payload.PeriodStart != periodStart || payload.PeriodEnd != periodEnd ||
		payload.Document != missing.Reference ||
		payload.ReceiptReference != missing.Receipt ||
		payload.StampDate != f7bStampDate || payload.Office != "A" {
		t.Fatalf("missing return notice payload = %+v", payload)
	}
	var schema struct {
		SchemaID      string `json:"schema_id"`
		SchemaVersion int    `json:"schema_version"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatalf("decode missing return notice schema: %v", err)
	}
	if schema.SchemaID != "FilingMissingReturnNotice" || schema.SchemaVersion != 1 {
		t.Fatalf("missing return notice schema = %s/%d",
			schema.SchemaID, schema.SchemaVersion)
	}
	var last int64
	var called bool
	if err := env.st.QueryRow(t.Context(),
		`SELECT last_value, is_called FROM filing_notice_number_seq`).
		Scan(&last, &called); err != nil {
		t.Fatalf("read notice number sequence: %v", err)
	}
	if last != 1 || !called {
		t.Fatalf("notice number sequence = %d called=%v, want 1 called", last, called)
	}
}

func f7hAssertMissingObligationStaysFiled(t *testing.T, env *f7bEnv, obligation string) {
	t.Helper()
	state, firstFiledOn, revision := f7hObligation(t, env.st, obligation)
	if state != obligationStateFiled || firstFiledOn != f7bStampDate || revision != 2 {
		t.Fatalf("missing document obligation = %s/%s/%d, want filed on original stamp date",
			state, firstFiledOn, revision)
	}
}

func TestF7hReceiptRefusesInconsistentMissingDocuments(t *testing.T) {
	t.Parallel()
	f := f7hSentBatch(t)
	ref1 := f.batch.Documents[0].Reference
	ref2 := f.batch.Documents[1].Reference
	before := f7hSnapshot(t, f.env.st)
	cases := []struct {
		name            string
		body            string
		status          int
		pointer, reason string
	}{
		{"short count without missing", f7hReceiptBody(19),
			http.StatusConflict, pointerPhysicalCount, string(domain.ReasonCountMismatch)},
		{"full count with missing", f7hReceiptBody(20, ref1),
			http.StatusUnprocessableEntity, pointerMissingDocuments, "mismatch"},
		{"wrong missing list length", f7hReceiptBody(19, ref1, ref2),
			http.StatusUnprocessableEntity, pointerMissingDocuments, "mismatch"},
		{"duplicate missing reference", f7hReceiptBody(18, ref1, ref1),
			http.StatusUnprocessableEntity, "/missing_documents/1", "mismatch"},
		{"blank missing reference", f7hReceiptBody(19, ""),
			http.StatusUnprocessableEntity, "/missing_documents/0", "mismatch"},
		{"unknown missing reference", f7hReceiptBody(19, "paper-unknown"),
			http.StatusUnprocessableEntity, "/missing_documents/0", "mismatch"},
		{"count above system", f7hReceiptBody(21, ref1),
			http.StatusConflict, pointerPhysicalCount, string(domain.ReasonCountMismatch)},
	}
	for _, tc := range cases {
		rec := f7gMove(t, f, f7gSecondDispatchOfficer(), f7gActionReceipt, tc.body)
		f7hAssertRefusal(t, f.env, before, rec, tc.status, tc.pointer, tc.reason)
	}
	rec := f7gMove(t, f, f7fDispatch("A"), f7gActionReceipt,
		f7hReceiptBody(19, ref1))
	f7hAssertRefusal(t, f.env, before, rec, http.StatusForbidden,
		pointerReceivedBy, string(domain.ReasonSeparationOfDuties))
}

func TestF7hDiscardRequiresOtherStandingVersion(t *testing.T) {
	t.Parallel()
	f := f7hSentBatch(t)
	missing := f.batch.Documents[0]
	f7fDecodeBatch(t, f7gMove(t, f, f7gSecondDispatchOfficer(), f7gActionReceipt,
		f7hReceiptBody(f7gBatchCount-1, missing.Reference)))
	before := f7hSnapshot(t, f.env.st)

	discardPath := "/api/v1/paper-documents/" + missing.Reference + "/discard"
	f7hAssertDiscardRefusals(t, f.env, before, discardPath, missing.Reference)

	f7hSeedStandingVersion(t, f.env.st, missing.Obligation)
	afterSeed := f7hSnapshot(t, f.env.st)
	rec := f7fRequest(t, f.env.handler, f7fDispatch("A"), http.MethodPost, discardPath, "")
	discarded := f7bDecodeDocument(t, rec, http.StatusOK)
	if discarded.Reference != missing.Reference ||
		discarded.State != DocumentStateDiscarded || discarded.Batch != "" ||
		discarded.StampDate != f7bStampDate || discarded.Revision != 4 ||
		discarded.Receipt.Reference != missing.Receipt {
		t.Fatalf("discarded document = %+v", discarded)
	}
	read := f7bDecodeDocument(t, f7bGet(t, f.env.handler, f7bIntake(),
		http.MethodGet, missing.Reference), http.StatusOK)
	if read.State != DocumentStateDiscarded || read.Revision != 4 {
		t.Fatalf("discarded document read back = %+v", read)
	}
	state, firstFiledOn, _ := f7hObligation(t, f.env.st, missing.Obligation)
	if state != obligationStateFiled || firstFiledOn != f7bStampDate {
		t.Fatalf("discard changed obligation = %s/%s, want filed on %s",
			state, firstFiledOn, f7bStampDate)
	}
	afterDiscard := f7hSnapshot(t, f.env.st)
	again := f7fRequest(t, f.env.handler, f7fDispatch("A"), http.MethodPost, discardPath, "")
	f7hAssertRefusal(t, f.env, afterDiscard, again, http.StatusConflict,
		pointerState, string(domain.ReasonInvalidState))
	if afterDiscard == afterSeed {
		t.Fatal("discard did not change stored state")
	}
}

func f7hAssertDiscardRefusals(t *testing.T, env *f7bEnv, before, discardPath,
	missingRef string,
) {
	t.Helper()
	cases := []struct {
		actor           auth.Principal
		method, path    string
		body            string
		status          int
		pointer, reason string
	}{
		{f7bApplicant(), http.MethodPost, discardPath, "",
			http.StatusForbidden, "/roles", "role_missing"},
		{f7fDispatch("B"), http.MethodPost, discardPath, "",
			http.StatusForbidden, "/office", "office_scope"},
		{f7fDispatchUnassigned(), http.MethodPost, discardPath, "",
			http.StatusForbidden, "/office", "office_scope"},
		{f7fDispatch("A"), http.MethodGet, discardPath, "",
			http.StatusMethodNotAllowed, "", ""},
		{f7fDispatch("A"), http.MethodPost,
			"/api/v1/paper-documents/paper-unknown/discard", "",
			http.StatusNotFound, "", ""},
		{f7fDispatch("A"), http.MethodPost, discardPath, "{",
			http.StatusBadRequest, "", ""},
		{f7fDispatch("A"), http.MethodPost, discardPath, "",
			http.StatusConflict, pointerObligation,
			string(domain.ReasonDiscardRequiresOtherVersion)},
		{f7fDispatch("A"), http.MethodPost,
			"/api/v1/paper-documents/" + f7hProceedingRef(t, env, missingRef) + "/discard", "",
			http.StatusConflict, pointerState, string(domain.ReasonInvalidState)},
	}
	for _, tc := range cases {
		rec := f7fRequest(t, env.handler, tc.actor, tc.method, tc.path, tc.body)
		f7hAssertRefusal(t, env, before, rec, tc.status, tc.pointer, tc.reason)
	}
	rec := f7fRequestNoPrincipal(t, env.handler, http.MethodPost, discardPath)
	f7hAssertRefusal(t, env, before, rec, http.StatusUnauthorized, "", "")
}

func f7hProceedingRef(t *testing.T, env *f7bEnv, missingRef string) string {
	t.Helper()
	var ref string
	if err := env.st.QueryRow(t.Context(),
		`SELECT reference FROM paper_document
		 WHERE state = 'batched' AND reference <> $1 ORDER BY reference LIMIT 1`,
		missingRef).Scan(&ref); err != nil {
		t.Fatalf("find proceeding paper document: %v", err)
	}
	return ref
}

func TestF7hTaxpayerPresentsMissingDocumentAgain(t *testing.T) {
	t.Parallel()
	f := f7hSentBatch(t)
	missing := f.batch.Documents[3]
	f7fDecodeBatch(t, f7gMove(t, f, f7gSecondDispatchOfficer(), f7gActionReceipt,
		f7hReceiptBody(f7gBatchCount-1, missing.Reference)))
	env := f.env
	tin := f7bValidTIN(t, env.pack)
	periodStart, periodEnd := f7hDocumentPeriod(t, env.st, missing.Reference)
	newStamp := "2027-01-25"

	before := f7hSnapshot(t, env.st)
	f7hAssertRepresentRefusals(t, env, before, tin, periodStart, newStamp, missing)

	env.clock.at = time.Date(2027, 1, 25, 10, 0, 0, 0, time.UTC)
	body := f7hRepresentBody(t, tin, periodStart, newStamp, "A",
		missing.Reference)
	oldDigest, oldSerial := f7hReceiptRow(t, env.st, missing.Receipt)
	rec := f7bPost(t, env.handler, f7bIntake(), body, "f7h-represent")
	view := f7bDecodeDocument(t, rec, http.StatusCreated)
	want := f7hRepresentWant{
		missing: missing, tin: tin, periodStart: periodStart,
		periodEnd: periodEnd, newStamp: newStamp,
	}
	f7hAssertRepresentedView(t, env, view, want)
	f7hAssertRepresentedStored(t, env, view, missing, newStamp, oldDigest, oldSerial)

	afterRepresent := f7hSnapshot(t, env.st)
	replay := f7bPost(t, env.handler, f7bIntake(), body, "f7h-represent")
	if got := f7hSnapshot(t, env.st); got != afterRepresent {
		t.Fatalf("idempotent re-presentation changed state: before=%s after=%s",
			afterRepresent, got)
	}
	replayed := f7bDecodeDocument(t, replay, http.StatusCreated)
	if replayed.Reference != view.Reference || replayed.Revision != view.Revision ||
		replayed.Receipt.Reference != view.Receipt.Reference ||
		replayed.StampDate != view.StampDate || replayed.State != view.State {
		t.Fatalf("replayed representation = %+v, want %+v", replayed, view)
	}
	second := f7bPost(t, env.handler, f7bIntake(), body, "f7h-represent-again")
	f7hAssertRefusal(t, env, afterRepresent, second, http.StatusConflict,
		pointerState, string(domain.ReasonInvalidState))
}

func f7hAssertRepresentRefusals(t *testing.T, env *f7bEnv, before, tin, periodStart,
	newStamp string, missing BatchDocumentView,
) {
	t.Helper()
	otherTin := f7hSecondTIN(t, env.pack)
	batched := f7hProceedingRef(t, env, missing.Reference)
	batchedPeriod, _ := f7hDocumentPeriod(t, env.st, batched)
	validStamp := f7bStampDate
	cases := []struct {
		name            string
		body            string
		status          int
		pointer, reason string
	}{
		{"unknown document", f7hRepresentBody(t, tin, periodStart,
			validStamp, "A", "paper-unknown"),
			http.StatusNotFound, "", ""},
		{"wrong tin", f7hRepresentBody(t, otherTin, periodStart,
			validStamp, "A", missing.Reference),
			http.StatusUnprocessableEntity, "/tin", "mismatch"},
		{"wrong return type", f7hRepresentBodyWithType(t, tin, "paye_monthly",
			periodStart, validStamp, "A", missing.Reference),
			http.StatusUnprocessableEntity, "/return_type", "mismatch"},
		{"wrong period", f7hRepresentBody(t, tin, "2026-05-01",
			validStamp, "A", missing.Reference),
			http.StatusUnprocessableEntity, "/period_start", "mismatch"},
		{"wrong office", f7hRepresentBody(t, tin, periodStart,
			validStamp, "B", missing.Reference),
			http.StatusUnprocessableEntity, "/office", "mismatch"},
		{"future stamp date", f7hRepresentBody(t, tin, periodStart,
			newStamp, "A", missing.Reference),
			http.StatusUnprocessableEntity, "/stamp_date", "stamp_date_in_future"},
		{"not missing", f7hRepresentBody(t, tin, batchedPeriod,
			validStamp, "A", batched),
			http.StatusConflict, pointerState, string(domain.ReasonInvalidState)},
	}
	for _, tc := range cases {
		rec := f7bPost(t, env.handler, f7bIntake(), tc.body, "f7h-refuse-"+tc.name)
		f7hAssertRefusal(t, env, before, rec, tc.status, tc.pointer, tc.reason)
	}
	rec := f7bPost(t, env.handler, f7bIntakeOfficeB(),
		f7hRepresentBody(t, tin, periodStart, validStamp, "A",
			missing.Reference), "f7h-refuse-office")
	f7hAssertRefusal(t, env, before, rec, http.StatusForbidden,
		"/office", string(domain.ReasonOfficeScope))
	rec = f7bPost(t, env.handler, f7bIntake(),
		f7hRepresentBody(t, tin, periodStart, newStamp, "A",
			missing.Reference), "")
	f7hAssertRefusal(t, env, before, rec, http.StatusBadRequest,
		"/idempotency_key", "idempotency_key_required")
}

type f7hRepresentWant struct {
	missing                               BatchDocumentView
	tin, periodStart, periodEnd, newStamp string
}

func f7hAssertRepresentedView(t *testing.T, env *f7bEnv, view DocumentView,
	want f7hRepresentWant,
) {
	t.Helper()
	missing, tin := want.missing, want.tin
	periodStart, periodEnd, newStamp := want.periodStart, want.periodEnd, want.newStamp
	if view.Reference != missing.Reference || view.State != DocumentStateReceived ||
		view.StampDate != newStamp || view.Revision != 4 || view.Batch != "" ||
		view.Office != "A" || view.CaptureMode != "double" ||
		view.Receipt.Reference == missing.Receipt {
		t.Fatalf("represented document = %+v", view)
	}
	receipt := view.Receipt
	if receipt.Reference != "receipt-000021" ||
		receipt.Kind != filing.ReceiptKindFactOfFiling ||
		receipt.FiledOn != newStamp ||
		!receipt.FiledAt.Equal(env.clock.at.UTC()) ||
		!receipt.IssuedAt.Equal(env.clock.at.UTC()) ||
		receipt.CredentialReference != "cred-"+receipt.Serial ||
		!strings.HasPrefix(receipt.Serial, "CLFACTOF-") ||
		receipt.PrintCount != 0 || receipt.RevokedAt != nil {
		t.Fatalf("represented receipt = %+v", receipt)
	}
	digest, err := canon.Digest(map[string]any{
		"document": view.Reference, "obligation": view.Obligation,
		"registration_reference": view.RegistrationReference,
		"taxpayer_reference":     "taxpayer-" + tin, "return_type": view.ReturnType,
		"period_start": periodStart, "period_end": periodEnd,
		"stamp_date": newStamp, "office": "A", "received_by": "principal-intake-a",
	})
	if err != nil {
		t.Fatalf("digest represented document: %v", err)
	}
	credential := "signed:" + digest + ":" + newStamp +
		":1:taxpayer-" + tin + ":vat_monthly:" + periodStart + ":" + periodEnd
	if receipt.Digest != digest || receipt.Credential != credential {
		t.Fatalf("represented receipt digest/credential = %s/%s", receipt.Digest, receipt.Credential)
	}
}

func f7hAssertRepresentedStored(t *testing.T, env *f7bEnv, view DocumentView,
	missing BatchDocumentView, newStamp, oldDigest, oldSerial string,
) {
	t.Helper()
	state, receipt, stampDate, revision := f7hDocumentState(t, env.st, missing.Reference)
	if state != DocumentStateReceived || receipt != view.Receipt.Reference ||
		stampDate != newStamp || revision != 4 {
		t.Fatalf("stored represented document = %s/%s/%s/%d",
			state, receipt, stampDate, revision)
	}
	state, firstFiledOn, revision := f7hObligation(t, env.st, missing.Obligation)
	if state != obligationStateFiled || firstFiledOn != newStamp || revision != 3 {
		t.Fatalf("represented obligation = %s/%s/%d, want filed on %s",
			state, firstFiledOn, revision, newStamp)
	}
	var storedDigest, storedSerial string
	var oldRevoked *time.Time
	if err := env.st.QueryRow(t.Context(),
		`SELECT digest, serial, revoked_at FROM filing_receipt WHERE reference = $1`,
		missing.Receipt).Scan(&storedDigest, &storedSerial, &oldRevoked); err != nil {
		t.Fatalf("read previous receipt %s: %v", missing.Receipt, err)
	}
	if storedDigest != oldDigest || storedSerial != oldSerial || oldRevoked != nil {
		t.Fatalf("previous receipt changed = %s/%s/%v", storedDigest, storedSerial, oldRevoked)
	}
	var receipts, fact, notices, events int
	if err := env.st.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM filing_receipt),
		(SELECT count(*) FROM outbox WHERE event_type = $1),
		(SELECT count(*) FROM outbox WHERE event_type = $2),
		(SELECT count(*) FROM outbox)`,
		filing.EventType(filing.ActionFilingFactOfFilingReceipt),
		filing.EventType(filing.ActionFilingMissingReturnNotice)).
		Scan(&receipts, &fact, &notices, &events); err != nil {
		t.Fatalf("read represented counts: %v", err)
	}
	if receipts != f7gBatchCount+1 || fact != f7gBatchCount+1 || notices != 1 ||
		events != f7gBatchCount+2 {
		t.Fatalf("represented counts = receipts %d fact %d notices %d events %d",
			receipts, fact, notices, events)
	}
	var raw []byte
	if err := env.st.QueryRow(t.Context(),
		`SELECT data FROM outbox WHERE event_id = $1`,
		"filing-fact-of-filing-receipt:"+missing.Reference+":r4").Scan(&raw); err != nil {
		t.Fatalf("read represented fact receipt event: %v", err)
	}
	var payload filing.FactOfFilingReceiptPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode represented fact receipt payload: %v", err)
	}
	if payload.Document != missing.Reference ||
		payload.Receipt != view.Receipt.Reference ||
		payload.StampDate != newStamp ||
		payload.Digest != view.Receipt.Digest {
		t.Fatalf("represented fact receipt payload = %+v", payload)
	}
}

func TestF7hServiceUnavailableRefuses(t *testing.T) {
	t.Parallel()
	var nilService *Service
	if _, err := nilService.DiscardDocument(t.Context(), f7fDispatch("A"),
		"paper-1"); err == nil {
		t.Fatal("nil service DiscardDocument succeeded, want error")
	}
	svc := NewService(nil, f7bPack(t), nil)
	if _, err := svc.DiscardDocument(t.Context(), f7fDispatch("A"),
		"paper-1"); err == nil {
		t.Fatal("unavailable store DiscardDocument succeeded, want error")
	}
	tin := f7bValidTIN(t, f7bPack(t))
	if _, err := svc.CreateReceipt(t.Context(), f7bIntake(), ReceiptInput{
		TIN: tin, ReturnType: f7hReturnType, PeriodStart: "2026-12-01",
		StampDate: f7bStampDate, Office: "A", Document: "paper-1",
	}); err == nil {
		t.Fatal("unavailable store represented receipt succeeded, want error")
	}
}
