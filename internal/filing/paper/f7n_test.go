package paper

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

type f7nEnv struct {
	*f7bEnv
	requests http.Handler
	applier  *IntakeCorrectionApplier
}

func newF7nEnv(t *testing.T, packOpts *f7nPackOptions) *f7nEnv {
	t.Helper()
	if packOpts == nil {
		packOpts = &f7nPackOptions{}
	}
	base := newF7bEnv(t, packOpts.pack)
	applier := NewIntakeCorrectionApplier(base.pack, packOpts.signerOr(f7bFakeSigner{}))
	requests := filing.NewRequestHandler(base.st, base.pack, base.clock,
		filing.WithIntakeCorrectionApplier(applier))
	return &f7nEnv{f7bEnv: base, requests: requests, applier: applier}
}

type f7nPackOptions struct {
	pack   *countrypack.Pack
	signer filing.ReceiptSigner
}

func (o *f7nPackOptions) signerOr(fallback filing.ReceiptSigner) filing.ReceiptSigner {
	if o.signer != nil {
		return o.signer
	}
	return fallback
}

func f7nSupervisor() auth.Principal {
	return auth.Principal{
		ID: "principal-supervisor-a", Roles: []auth.Role{auth.RoleSupervisor},
		Office: "A", Offices: []auth.Office{"A"}, Segments: []string{"small"},
	}
}

func f7nSupervisorB() auth.Principal {
	return auth.Principal{
		ID: "principal-supervisor-b", Roles: []auth.Role{auth.RoleSupervisor},
		Office: "B", Offices: []auth.Office{"B"}, Segments: []string{"small"},
	}
}

func f7nSupervisorIntakeSame() auth.Principal {
	return auth.Principal{
		ID:     "principal-intake-a",
		Roles:  []auth.Role{RoleIntakeOfficer, auth.RoleSupervisor},
		Office: "A", Offices: []auth.Office{"A"}, Segments: []string{"small"},
	}
}

func f7nBody(t *testing.T, fields map[string]any) string {
	t.Helper()
	data, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("encode correction body: %v", err)
	}
	return string(data)
}

func f7nCorrectionPath(document string) string {
	return "/api/v1/paper-documents/" + document + "/intake-corrections"
}

func f7nPost(t *testing.T, handler http.Handler, actor auth.Principal,
	document, body string,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(auth.WithPrincipal(t.Context(), actor),
		http.MethodPost, f7nCorrectionPath(document), strings.NewReader(body))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func f7nPostNoPrincipal(t *testing.T, handler http.Handler, document, body string,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
		f7nCorrectionPath(document), strings.NewReader(body))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func f7nDecide(t *testing.T, handler http.Handler, actor auth.Principal,
	requestRef, body string,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(auth.WithPrincipal(t.Context(), actor),
		http.MethodPost, "/api/v1/filing-requests/"+requestRef+"/decision",
		strings.NewReader(body))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func f7nDecodeRequest(t *testing.T, rec *httptest.ResponseRecorder, want int) filing.RequestView {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, want, rec.Body.String())
	}
	var view filing.RequestView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode filing request: %v; body=%s", err, rec.Body.String())
	}
	return view
}

func f7nSnapshot(t *testing.T, st *store.Store) string {
	t.Helper()
	base := f7bSnapshot(t, st)
	var requests string
	if err := st.QueryRow(t.Context(),
		`SELECT COALESCE((SELECT string_agg(to_jsonb(r)::text, ',' ORDER BY r.reference)
		                  FROM request r), '') || '|' ||
		        COALESCE((SELECT string_agg(to_jsonb(h)::text, ','
		                  ORDER BY h.request, h.sequence)
		                  FROM request_history h), '') || '|' ||
		        COALESCE((SELECT string_agg(to_jsonb(v)::text, ',' ORDER BY v.id)
		                  FROM request_vote v), '')`).Scan(&requests); err != nil {
		t.Fatalf("read F7n request snapshot: %v", err)
	}
	return base + "|" + requests
}

func f7nAssertUnchanged(t *testing.T, st *store.Store, before, name string) {
	t.Helper()
	if after := f7nSnapshot(t, st); after != before {
		t.Fatalf("%s changed state:\nbefore=%s\nafter=%s", name, before, after)
	}
}

func f7nCreateReceipt(t *testing.T, env *f7nEnv, tin string) DocumentView {
	t.Helper()
	rec := f7bPost(t, env.handler, f7bIntake(), f7bValidBody(t, tin), "f7n-receipt")
	return f7bDecodeDocument(t, rec, http.StatusCreated)
}

func f7nSeedTarget(t *testing.T, env *f7nEnv) {
	t.Helper()
	f7bSeedObligation(t, env.st, "ob-2", "typereg-1", "2027-01-01", "2027-01-01", "open")
}

func TestF7nApprovedPeriodCorrectionRestoresAndRefilesObligations(t *testing.T) {
	t.Parallel()
	env := newF7nEnv(t, nil)
	tin := f7bValidTIN(t, env.pack)
	f7bSeedOpen(t, env.f7bEnv, tin)
	f7nSeedTarget(t, env)
	original := f7nCreateReceipt(t, env, tin)
	before := f7nSnapshot(t, env.st)

	proposed := f7nDecodeRequest(t, f7nPost(t, env.handler, f7bIntake(), original.Reference,
		f7nBody(t, map[string]any{
			"reason":       "Counter logged the wrong quarter",
			"period_start": "2027-01-01",
		})), http.StatusCreated)
	f7nAssertProposedView(t, proposed, original.Reference)
	if f7nSnapshot(t, env.st) == before {
		t.Fatal("proposed correction changed stored state before approval")
	}

	approved := f7nDecodeRequest(t, f7nDecide(t, env.requests, f7nSupervisor(),
		proposed.Reference, `{"decision":"approve"}`), http.StatusOK)
	f7nAssertApprovedView(t, approved)
	f7nAssertMovedRows(t, env, original, proposed.Reference, approved.ResultingDocument)
	f7nAssertMovedObligations(t, env, original, proposed.Reference, approved.ResultingDocument)
	f7nAssertMovedEvents(t, env, original, approved.ResultingDocument)
}

func f7nAssertProposedView(t *testing.T, view filing.RequestView, document string) {
	t.Helper()
	if !strings.HasPrefix(view.Reference, "request-") ||
		view.Kind != filing.RequestKindIntakeCorrection ||
		view.SubjectKind != filing.RequestSubjectPaperDocument ||
		view.SubjectReference != document || view.SubjectRevision != 1 ||
		view.State != filing.RequestStateProposed ||
		view.ProposedBy != "principal-intake-a" || view.Office != "A" ||
		view.Reason != "Counter logged the wrong quarter" ||
		view.ReturnType != "vat_monthly" || view.PeriodStart != "2027-01-01" ||
		view.Revision != 1 || len(view.History) != 1 ||
		view.History[0].ToState != filing.RequestStateProposed {
		t.Fatalf("proposed intake correction = %+v", view)
	}
}

func f7nAssertApprovedView(t *testing.T, view filing.RequestView) {
	t.Helper()
	if view.State != filing.RequestStateApproved || view.Revision != 2 ||
		len(view.History) != 2 || view.History[1].ToState != "approved" ||
		view.History[1].Actor != "principal-supervisor-a" ||
		!strings.HasPrefix(view.ResultingDocument, "paper-") {
		t.Fatalf("approved intake correction = %+v", view)
	}
}

func f7nAssertMovedRows(t *testing.T, env *f7nEnv, original DocumentView,
	requestRef, newRef string,
) {
	t.Helper()
	if newRef == original.Reference {
		t.Fatalf("replacement document reused original reference %q", newRef)
	}
	f7nAssertCounts(t, env.st, 2, 2, 2)
	old := f7bDecodeDocument(t, f7bGet(t, env.handler, f7bIntake(),
		http.MethodGet, original.Reference), http.StatusOK)
	if old.State != DocumentStateCorrected || old.Revision != 2 ||
		old.Receipt.Reference != original.Receipt.Reference ||
		old.Receipt.RevokedAt == nil || old.Receipt.Digest != original.Receipt.Digest {
		t.Fatalf("original document after correction = %+v", old)
	}
	replacement := f7bDecodeDocument(t, f7bGet(t, env.handler, f7bIntake(),
		http.MethodGet, newRef), http.StatusOK)
	if replacement.Reference != newRef || replacement.State != DocumentStateReceived ||
		replacement.Obligation != "ob-2" || replacement.StampDate != original.StampDate ||
		replacement.RegistrationReference != original.RegistrationReference ||
		replacement.ReturnType != original.ReturnType || replacement.Revision != 1 ||
		replacement.Receipt.Reference == original.Receipt.Reference ||
		replacement.Receipt.RevokedAt != nil ||
		replacement.Receipt.Digest == original.Receipt.Digest ||
		replacement.Receipt.FiledOn != original.StampDate ||
		replacement.ReceivedBy != original.ReceivedBy {
		t.Fatalf("replacement document = %+v", replacement)
	}
	f7nAssertStoredCorrectionRequest(t, env.st, requestRef, original.Reference, newRef)
}

func f7nAssertCounts(t *testing.T, st *store.Store, docs, receipts, events int) {
	t.Helper()
	var gotDocs, gotReceipts, gotEvents int
	if err := st.QueryRow(t.Context(),
		`SELECT (SELECT count(*) FROM paper_document),
		        (SELECT count(*) FROM filing_receipt),
		        (SELECT count(*) FROM outbox)`).Scan(&gotDocs, &gotReceipts, &gotEvents); err != nil {
		t.Fatalf("count F7n rows: %v", err)
	}
	if gotDocs != docs || gotReceipts != receipts || gotEvents != events {
		t.Fatalf("counts = documents %d receipts %d events %d, want %d/%d/%d",
			gotDocs, gotReceipts, gotEvents, docs, receipts, events)
	}
}

func f7nAssertStoredCorrectionRequest(t *testing.T, st *store.Store,
	requestRef, documentRef, newRef string,
) {
	t.Helper()
	var kind, subjectKind, subjectRef, proposedBy, state string
	var resulting string
	if err := st.QueryRow(t.Context(),
		`SELECT kind, subject_kind, subject_reference, proposed_by, state,
		        payload->>'resulting_document'
		 FROM request WHERE reference = $1`, requestRef).
		Scan(&kind, &subjectKind, &subjectRef, &proposedBy, &state, &resulting); err != nil {
		t.Fatalf("read correction request %s: %v", requestRef, err)
	}
	if kind != filing.RequestKindIntakeCorrection ||
		subjectKind != filing.RequestSubjectPaperDocument ||
		subjectRef != documentRef || proposedBy != "principal-intake-a" ||
		state != filing.RequestStateApproved || resulting != newRef {
		t.Fatalf("stored request = %s/%s/%s by %s %s result %s",
			kind, subjectKind, subjectRef, proposedBy, state, resulting)
	}
}

func f7nAssertMovedObligations(t *testing.T, env *f7nEnv, original DocumentView,
	requestRef, newRef string,
) {
	t.Helper()
	f7nAssertObligationRow(t, env.st, "ob-1", "open", "", 3)
	f7nAssertObligationRow(t, env.st, "ob-2", "filed", original.StampDate, 2)
	f7nAssertHistoryRow(t, env.st, f7nHistoryRow{
		obligation: "ob-1", sequence: 1, from: "open", to: "filed",
		cause: "filed", source: original.Reference, actor: "principal-intake-a",
	})
	f7nAssertHistoryRow(t, env.st, f7nHistoryRow{
		obligation: "ob-1", sequence: 2, from: "filed", to: "open",
		cause: "intake_correction", source: requestRef, actor: "principal-supervisor-a",
	})
	f7nAssertHistoryRow(t, env.st, f7nHistoryRow{
		obligation: "ob-2", sequence: 1, from: "open", to: "filed",
		cause: "filed", source: newRef, actor: "principal-supervisor-a",
	})
}

func f7nAssertObligationRow(t *testing.T, st *store.Store, ref, state,
	firstFiledOn string, revision int,
) {
	t.Helper()
	var gotState, gotFirst string
	var gotRevision int
	if err := st.QueryRow(t.Context(),
		`SELECT state, first_filed_on, revision FROM obligation WHERE reference = $1`, ref).
		Scan(&gotState, &gotFirst, &gotRevision); err != nil {
		t.Fatalf("read obligation %s: %v", ref, err)
	}
	if gotState != state || gotFirst != firstFiledOn || gotRevision != revision {
		t.Fatalf("obligation %s = %s/%q rev %d, want %s/%q rev %d",
			ref, gotState, gotFirst, gotRevision, state, firstFiledOn, revision)
	}
}

type f7nHistoryRow struct {
	obligation string
	sequence   int
	from       string
	to         string
	cause      string
	source     string
	actor      string
}

func f7nAssertHistoryRow(t *testing.T, st *store.Store, want f7nHistoryRow) {
	t.Helper()
	var gotFrom, gotTo, gotCause, gotSource, gotActor string
	if err := st.QueryRow(t.Context(),
		`SELECT from_state, to_state, cause, source_event, actor
		 FROM obligation_history WHERE obligation = $1 AND sequence = $2`,
		want.obligation, want.sequence).Scan(
		&gotFrom, &gotTo, &gotCause, &gotSource, &gotActor); err != nil {
		t.Fatalf("read obligation history %s/%d: %v",
			want.obligation, want.sequence, err)
	}
	if gotFrom != want.from || gotTo != want.to || gotCause != want.cause ||
		gotSource != want.source || gotActor != want.actor {
		t.Fatalf("history %s/%d = %s->%s %s %s %s, want %s->%s %s %s %s",
			want.obligation, want.sequence, gotFrom, gotTo, gotCause, gotSource, gotActor,
			want.from, want.to, want.cause, want.source, want.actor)
	}
}

func f7nAssertMovedEvents(t *testing.T, env *f7nEnv, original DocumentView,
	newRef string,
) {
	t.Helper()
	var eventType, subject string
	var raw []byte
	if err := env.st.QueryRow(t.Context(),
		`SELECT event_type, subject, data FROM outbox
		 WHERE event_id = $1`, "filing-fact-of-filing-receipt:"+newRef).
		Scan(&eventType, &subject, &raw); err != nil {
		t.Fatalf("read revised receipt event: %v", err)
	}
	if eventType != filing.EventType(filing.ActionFilingFactOfFilingReceipt) ||
		subject != original.RegistrationReference {
		t.Fatalf("revised event = %s %s", eventType, subject)
	}
	var payload filing.FactOfFilingReceiptPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode revised receipt event: %v", err)
	}
	if payload.Document != newRef || payload.Obligation != "ob-2" ||
		payload.PeriodStart != "2027-01-01" || payload.StampDate != original.StampDate ||
		payload.Digest == original.Receipt.Digest {
		t.Fatalf("revised receipt payload = %+v", payload)
	}
}

func TestF7nApprovedAttachmentOnlyCorrectionIssuesNoNewReceipt(t *testing.T) {
	t.Parallel()
	env := newF7nEnv(t, nil)
	tin := f7bValidTIN(t, env.pack)
	f7bSeedOpen(t, env.f7bEnv, tin)
	original := f7nCreateReceipt(t, env, tin)
	digest := strings.Repeat("b", 64)
	fields := map[string]any{
		"reason": "Correct attachment evidence",
		"attachments": []any{map[string]any{
			"code": "AUDITED_STATEMENTS", "evidence_reference": "EVID-2", "digest": digest,
		}},
	}
	proposed := f7nDecodeRequest(t, f7nPost(t, env.handler, f7bIntake(),
		original.Reference, f7nBody(t, fields)), http.StatusCreated)
	proposedHistory := f7nSnapshot(t, env.st)
	if proposedHistory == "" {
		t.Fatal("empty snapshot")
	}

	approved := f7nDecodeRequest(t, f7nDecide(t, env.requests, f7nSupervisor(),
		proposed.Reference, `{"decision":"approve"}`), http.StatusOK)
	if approved.State != filing.RequestStateApproved ||
		approved.ResultingDocument == original.Reference ||
		approved.ResultingDocument == "" {
		t.Fatalf("approved attachment correction = %+v", approved)
	}
	f7nAssertCounts(t, env.st, 2, 1, 1)
	f7nAssertAttachmentOnlyRows(t, env, original, approved.ResultingDocument, digest)
	f7nAssertAttachmentObligationUnchanged(t, env, original)
}

func f7nAssertAttachmentOnlyRows(t *testing.T, env *f7nEnv, original DocumentView,
	newRef, digest string,
) {
	t.Helper()
	var revokedAt *string
	var count int
	if err := env.st.QueryRow(t.Context(),
		`SELECT count(*), max(revoked_at::text) FROM filing_receipt`).
		Scan(&count, &revokedAt); err != nil {
		t.Fatalf("read receipt after attachment correction: %v", err)
	}
	if count != 1 || revokedAt != nil {
		t.Fatalf("receipts after attachment correction = %d revoked_at %v", count, revokedAt)
	}
	old := f7bDecodeDocument(t, f7bGet(t, env.handler, f7bIntake(),
		http.MethodGet, original.Reference), http.StatusOK)
	if old.State != DocumentStateCorrected || old.Revision != 2 ||
		old.Receipt.Reference != original.Receipt.Reference ||
		old.Receipt.RevokedAt != nil {
		t.Fatalf("original document after attachment correction = %+v", old)
	}
	replacement := f7bDecodeDocument(t, f7bGet(t, env.handler, f7bIntake(),
		http.MethodGet, newRef), http.StatusOK)
	if replacement.State != DocumentStateReceived || replacement.Revision != 1 ||
		replacement.Obligation != original.Obligation ||
		replacement.Receipt.Reference != original.Receipt.Reference ||
		replacement.Receipt.RevokedAt != nil ||
		replacement.Receipt.Digest != original.Receipt.Digest {
		t.Fatalf("replacement document after attachment correction = %+v", replacement)
	}
	var encoded []byte
	if err := env.st.QueryRow(t.Context(),
		`SELECT attachments FROM paper_document WHERE reference = $1`, newRef).
		Scan(&encoded); err != nil {
		t.Fatalf("read replacement attachments: %v", err)
	}
	var got []filing.IntakeCorrectionAttachment
	if err := json.Unmarshal(encoded, &got); err != nil {
		t.Fatalf("decode replacement attachments: %v", err)
	}
	want := []filing.IntakeCorrectionAttachment{{
		Code: "AUDITED_STATEMENTS", EvidenceReference: "EVID-2", Digest: digest,
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("replacement attachments = %+v, want %+v", got, want)
	}
}

func f7nAssertAttachmentObligationUnchanged(t *testing.T, env *f7nEnv, original DocumentView) {
	t.Helper()
	f7nAssertObligationRow(t, env.st, "ob-1", "filed", original.StampDate, 2)
	var history int
	if err := env.st.QueryRow(t.Context(),
		`SELECT count(*) FROM obligation_history`).Scan(&history); err != nil {
		t.Fatalf("count obligation history: %v", err)
	}
	if history != 1 {
		t.Fatalf("obligation history rows = %d, want 1", history)
	}
}

func TestF7nApprovedBranchCorrectionMovesToTargetRegistration(t *testing.T) {
	t.Parallel()
	env := newF7nEnv(t, nil)
	tin := f7bValidTIN(t, env.pack)
	f7bSeedOpen(t, env.f7bEnv, tin)
	if _, err := env.st.Exec(t.Context(),
		`UPDATE registration_view SET branch_reference = 'BR1'
		 WHERE registration_reference = 'typereg-1'`); err != nil {
		t.Fatalf("set original branch: %v", err)
	}
	f7nSeedBranch(t, env, tin)
	original := f7nCreateReceipt(t, env, tin)

	proposed := f7nDecodeRequest(t, f7nPost(t, env.handler, f7bIntake(),
		original.Reference, f7nBody(t, map[string]any{
			"reason": "Counter selected the wrong branch", "branch_reference": "BR2",
		})), http.StatusCreated)
	if proposed.BranchReference != "BR2" {
		t.Fatalf("proposed branch correction = %+v", proposed)
	}
	approved := f7nDecodeRequest(t, f7nDecide(t, env.requests, f7nSupervisor(),
		proposed.Reference, `{"decision":"approve"}`), http.StatusOK)
	newRef := approved.ResultingDocument
	if newRef == "" {
		t.Fatal("branch correction produced no replacement document")
	}
	replacement := f7bDecodeDocument(t, f7bGet(t, env.handler, f7bIntake(),
		http.MethodGet, newRef), http.StatusOK)
	if replacement.RegistrationReference != "typereg-2" ||
		replacement.Obligation != "ob-branch" || replacement.State != DocumentStateReceived ||
		replacement.Receipt.Reference == original.Receipt.Reference ||
		replacement.Receipt.RevokedAt != nil {
		t.Fatalf("branch replacement document = %+v", replacement)
	}
	old := f7bDecodeDocument(t, f7bGet(t, env.handler, f7bIntake(),
		http.MethodGet, original.Reference), http.StatusOK)
	if old.State != DocumentStateCorrected || old.Receipt.RevokedAt == nil {
		t.Fatalf("branch original document = %+v", old)
	}
	f7nAssertObligationRow(t, env.st, "ob-1", "open", "", 3)
	f7nAssertObligationRow(t, env.st, "ob-branch", "filed", original.StampDate, 2)
	f7nAssertCounts(t, env.st, 2, 2, 2)
}

func f7nSeedBranch(t *testing.T, env *f7nEnv, tin string) {
	t.Helper()
	if _, err := env.st.Exec(t.Context(),
		`INSERT INTO registration_view
		 (registration_reference, taxpayer_reference, tin, tax_type, branch_reference,
		  office, segment, owner_principal, parent_state, state, effective_start,
		  frequency, fiscal_year_end, view_state, revision)
		 VALUES ('typereg-2', $1, $2, 'vat', 'BR2', 'A', 'small', 'principal-owner',
		         'active', 'active', '2026-12-15', 'monthly', '12-31', $3, 1)`,
		"taxpayer-"+tin, tin, filing.ViewReady); err != nil {
		t.Fatalf("insert second branch registration: %v", err)
	}
	if _, err := env.st.Exec(t.Context(),
		`INSERT INTO obligation
		 (reference, registration_reference, return_type, period_start, period_end,
		  opens_on, statutory_due_date, effective_due_date, state, revision)
		 VALUES ('ob-branch', 'typereg-2', 'vat_monthly', '2026-12-01', '2027-01-01',
		         '2027-01-01', '2027-02-20', '2027-02-20', 'open', 1)`); err != nil {
		t.Fatalf("insert branch obligation: %v", err)
	}
}

func TestF7nRefusesCorrectionAfterCaptureStarted(t *testing.T) {
	t.Parallel()
	env := newF7nEnv(t, nil)
	tin := f7bValidTIN(t, env.pack)
	f7bSeedOpen(t, env.f7bEnv, tin)
	f7nSeedTarget(t, env)
	original := f7nCreateReceipt(t, env, tin)
	if _, err := env.st.Exec(t.Context(),
		`UPDATE paper_document SET state = 'in_capture' WHERE reference = $1`,
		original.Reference); err != nil {
		t.Fatalf("move document to capture: %v", err)
	}
	before := f7nSnapshot(t, env.st)
	rec := f7nPost(t, env.handler, f7bIntake(), original.Reference,
		f7nBody(t, map[string]any{
			"reason": "Wrong quarter", "period_start": "2027-01-01",
		}))
	f7bAssertProblem(t, rec, http.StatusConflict, "/state", "capture_started")
	f7nAssertUnchanged(t, env.st, before, "capture-started refusal")
}

func TestF7nRefusesCorrectionApprovalOnceCaptureStarts(t *testing.T) {
	t.Parallel()
	env := newF7nEnv(t, nil)
	tin := f7bValidTIN(t, env.pack)
	f7bSeedOpen(t, env.f7bEnv, tin)
	f7nSeedTarget(t, env)
	original := f7nCreateReceipt(t, env, tin)
	proposed := f7nDecodeRequest(t, f7nPost(t, env.handler, f7bIntake(),
		original.Reference, f7nBody(t, map[string]any{
			"reason": "Wrong quarter", "period_start": "2027-01-01",
		})), http.StatusCreated)
	if _, err := env.st.Exec(t.Context(),
		`UPDATE paper_document SET state = 'in_capture' WHERE reference = $1`,
		original.Reference); err != nil {
		t.Fatalf("move document to capture: %v", err)
	}
	before := f7nSnapshot(t, env.st)
	rec := f7nDecide(t, env.requests, f7nSupervisor(), proposed.Reference,
		`{"decision":"approve"}`)
	f7bAssertProblem(t, rec, http.StatusConflict, "/state", "capture_started")
	f7nAssertUnchanged(t, env.st, before, "capture-started decision refusal")
}

func TestF7nRefusesCorrectionToFiledPeriod(t *testing.T) {
	t.Parallel()
	env := newF7nEnv(t, nil)
	tin := f7bValidTIN(t, env.pack)
	f7bSeedOpen(t, env.f7bEnv, tin)
	f7nSeedTarget(t, env)
	if _, err := env.st.Exec(t.Context(),
		`UPDATE obligation SET state = 'filed', first_filed_on = '2027-01-18',
		        revision = 2 WHERE reference = 'ob-2'`); err != nil {
		t.Fatalf("mark target filed: %v", err)
	}
	original := f7nCreateReceipt(t, env, tin)
	before := f7nSnapshot(t, env.st)
	rec := f7nPost(t, env.handler, f7bIntake(), original.Reference,
		f7nBody(t, map[string]any{
			"reason": "Wrong quarter", "period_start": "2027-01-01",
		}))
	f7bAssertProblem(t, rec, http.StatusConflict, "/obligation", "return_already_filed")
	f7nAssertUnchanged(t, env.st, before, "filed target refusal")
}

func TestF7nValidationRefusesBadValuesWithoutWriting(t *testing.T) {
	t.Parallel()
	env := newF7nEnv(t, nil)
	tin := f7bValidTIN(t, env.pack)
	f7bSeedOpen(t, env.f7bEnv, tin)
	f7nSeedTarget(t, env)
	original := f7nCreateReceipt(t, env, tin)
	before := f7nSnapshot(t, env.st)
	digest := strings.Repeat("c", 64)
	cases := []struct {
		name   string
		fields map[string]any
		ptr    string
		reason string
	}{
		{"missing reason", map[string]any{"period_start": "2027-01-01"},
			"/reason", "reason_required"},
		{"long reason", map[string]any{
			"reason": strings.Repeat("x", 501), "period_start": "2027-01-01",
		}, "/reason", "too_long"},
		{"malformed period", map[string]any{
			"reason": "bad", "period_start": "01-01-2027",
		}, "/period_start", "invalid_format"},
		{"empty period", map[string]any{
			"reason": "bad", "period_start": " ",
		}, "/period_start", "required"},
		{"unknown period", map[string]any{
			"reason": "bad", "period_start": "2027-03-01",
		}, "/period_start", "unknown_code"},
		{"unknown branch", map[string]any{
			"reason": "bad", "branch_reference": "NOPE",
		}, "/branch_reference", "unknown_code"},
		{"no fields", map[string]any{"reason": "bad"},
			"/fields", "no_change"},
		{"same period", map[string]any{
			"reason": "bad", "period_start": "2026-12-01",
		}, "/fields", "no_change"},
		{"bad digest", map[string]any{
			"reason": "bad", "attachments": []any{map[string]any{
				"code": "AUDITED", "evidence_reference": "EVID-1", "digest": "short",
			}},
		}, "/attachments/0/digest", "invalid_format"},
		{"missing code", map[string]any{
			"reason": "bad", "attachments": []any{map[string]any{
				"evidence_reference": "EVID-1", "digest": digest,
			}},
		}, "/attachments/0/code", "required"},
		{"missing evidence", map[string]any{
			"reason": "bad", "attachments": []any{map[string]any{
				"code": "AUDITED", "digest": digest,
			}},
		}, "/attachments/0/evidence_reference", "required"},
		{"duplicate attachment", map[string]any{
			"reason": "bad", "attachments": []any{
				map[string]any{"code": "AUDITED", "evidence_reference": "EVID-1", "digest": digest},
				map[string]any{"code": "AUDITED", "evidence_reference": "EVID-2", "digest": digest},
			},
		}, "/attachments/1/code", "mismatch"},
	}
	for _, tc := range cases {
		rec := f7nPost(t, env.handler, f7bIntake(), original.Reference,
			f7nBody(t, tc.fields))
		f7bAssertProblem(t, rec, http.StatusUnprocessableEntity, tc.ptr, tc.reason)
		f7nAssertUnchanged(t, env.st, before, tc.name)
	}
	accepted := f7nPost(t, env.handler, f7bIntake(), original.Reference,
		f7nBody(t, map[string]any{
			"reason": "Valid correction", "period_start": "2027-01-01",
		}))
	f7nDecodeRequest(t, accepted, http.StatusCreated)
	if f7bSnapshot(t, env.st) == before {
		t.Fatal("valid correction did not write")
	}
}

func TestF7nAuthorizationAndRequestRefusals(t *testing.T) {
	t.Parallel()
	env := newF7nEnv(t, nil)
	tin := f7bValidTIN(t, env.pack)
	f7bSeedOpen(t, env.f7bEnv, tin)
	f7nSeedTarget(t, env)
	original := f7nCreateReceipt(t, env, tin)
	valid := f7nBody(t, map[string]any{
		"reason": "Wrong quarter", "period_start": "2027-01-01",
	})
	before := f7nSnapshot(t, env.st)
	f7bAssertProblem(t, f7nPost(t, env.handler, f7bApplicant(), original.Reference, valid),
		http.StatusForbidden, "/roles", "role_missing")
	f7bAssertProblem(t, f7nPost(t, env.handler, f7bChecker(), original.Reference, valid),
		http.StatusForbidden, "/roles", "role_missing")
	f7bAssertProblem(t, f7nPost(t, env.handler, f7bIntakeOfficeB(), original.Reference, valid),
		http.StatusForbidden, "/office", "office_scope")
	f7bAssertProblem(t, f7nPost(t, env.handler, f7bIntakeUnassigned(), original.Reference, valid),
		http.StatusForbidden, "/office", "office_scope")
	f7bAssertProblem(t, f7nPostNoPrincipal(t, env.handler, original.Reference, valid),
		http.StatusUnauthorized, "", "")
	f7bAssertProblem(t, f7nPost(t, env.handler, f7bIntake(), "paper-missing", valid),
		http.StatusNotFound, "", "")
	f7bAssertProblem(t, f7nPost(t, env.handler, f7bIntake(), original.Reference, "{"),
		http.StatusBadRequest, "", "")
	req := httptest.NewRequestWithContext(auth.WithPrincipal(t.Context(), f7bIntake()),
		http.MethodGet, f7nCorrectionPath(original.Reference), http.NoBody)
	method := httptest.NewRecorder()
	env.handler.ServeHTTP(method, req)
	if method.Code != http.StatusMethodNotAllowed || method.Header().Get("Allow") != "POST" {
		t.Fatalf("GET correction = %d Allow %q", method.Code, method.Header().Get("Allow"))
	}
	f7nAssertUnchanged(t, env.st, before, "authorization refusals")

	proposed := f7nDecodeRequest(t, f7nPost(t, env.handler, f7bIntake(),
		original.Reference, valid), http.StatusCreated)
	opened := f7nSnapshot(t, env.st)
	second := f7nPost(t, env.handler, f7bIntake(), original.Reference,
		f7nBody(t, map[string]any{
			"reason": "Another attempt", "period_start": "2027-01-01",
		}))
	f7bAssertProblem(t, second, http.StatusConflict, "/document", "request_already_open")
	f7nAssertUnchanged(t, env.st, opened, "open request refusal")

	f7bAssertProblem(t, f7nDecide(t, env.requests, f7bChecker(), proposed.Reference,
		`{"decision":"approve"}`), http.StatusForbidden, "/roles", "role_missing")
	f7bAssertProblem(t, f7nDecide(t, env.requests, f7nSupervisorB(), proposed.Reference,
		`{"decision":"approve"}`), http.StatusForbidden, "/office", "office_scope")
	f7bAssertProblem(t, f7nDecide(t, env.requests, f7nSupervisorIntakeSame(),
		proposed.Reference, `{"decision":"approve"}`),
		http.StatusForbidden, "/decider", "separation_of_duties")
	f7nAssertUnchanged(t, env.st, opened, "decision refusals")
}

func TestF7nRejectedCorrectionLeavesRowsUnchanged(t *testing.T) {
	t.Parallel()
	env := newF7nEnv(t, nil)
	tin := f7bValidTIN(t, env.pack)
	f7bSeedOpen(t, env.f7bEnv, tin)
	f7nSeedTarget(t, env)
	original := f7nCreateReceipt(t, env, tin)
	proposed := f7nDecodeRequest(t, f7nPost(t, env.handler, f7bIntake(),
		original.Reference, f7nBody(t, map[string]any{
			"reason": "Wrong quarter", "period_start": "2027-01-01",
		})), http.StatusCreated)
	beforeDecision := f7nSnapshot(t, env.st)
	missingReason := f7nDecide(t, env.requests, f7nSupervisor(), proposed.Reference,
		`{"decision":"reject"}`)
	f7bAssertProblem(t, missingReason, http.StatusUnprocessableEntity,
		"/reason", "reason_required")
	f7nAssertUnchanged(t, env.st, beforeDecision, "reject without reason")
	rejected := f7nDecodeRequest(t, f7nDecide(t, env.requests, f7nSupervisor(),
		proposed.Reference, `{"decision":"reject","reason":"Not a counter error"}`),
		http.StatusOK)
	if rejected.State != filing.RequestStateRejected ||
		rejected.ResultingDocument != "" {
		t.Fatalf("rejected correction = %+v", rejected)
	}
	read := f7bDecodeDocument(t, f7bGet(t, env.handler, f7bIntake(),
		http.MethodGet, original.Reference), http.StatusOK)
	if read.State != DocumentStateReceived || read.Receipt.RevokedAt != nil {
		t.Fatalf("document after rejection = %+v", read)
	}
	f7nAssertObligationRow(t, env.st, "ob-1", "filed", original.StampDate, 2)
	f7nAssertObligationRow(t, env.st, "ob-2", "open", "", 1)
	f7nAssertCounts(t, env.st, 1, 1, 1)
}

func TestF7nSignerFailureRollsBackApproval(t *testing.T) {
	t.Parallel()
	opts := &f7nPackOptions{signer: f7bFailSigner{}}
	env := newF7nEnv(t, opts)
	tin := f7bValidTIN(t, env.pack)
	f7bSeedOpen(t, env.f7bEnv, tin)
	f7nSeedTarget(t, env)
	original := f7nCreateReceipt(t, env, tin)
	proposed := f7nDecodeRequest(t, f7nPost(t, env.handler, f7bIntake(),
		original.Reference, f7nBody(t, map[string]any{
			"reason": "Wrong quarter", "period_start": "2027-01-01",
		})), http.StatusCreated)
	before := f7nSnapshot(t, env.st)
	rec := f7nDecide(t, env.requests, f7nSupervisor(), proposed.Reference,
		`{"decision":"approve"}`)
	f7bAssertProblem(t, rec, http.StatusInternalServerError, "", "")
	f7nAssertUnchanged(t, env.st, before, "signer failure rollback")
}

func TestF7nServiceUnavailableRefuses(t *testing.T) {
	t.Parallel()
	var nilService *Service
	if _, err := nilService.ProposeIntakeCorrection(t.Context(), f7bIntake(),
		"paper-1", IntakeCorrectionInput{Reason: "x"}); err == nil {
		t.Fatal("nil service ProposeIntakeCorrection succeeded, want error")
	}
	pack := f7bPack(t)
	service := NewService(nil, pack, nil)
	if _, err := service.ProposeIntakeCorrection(t.Context(), f7bIntake(),
		"paper-1", IntakeCorrectionInput{Reason: "x"}); err == nil {
		t.Fatal("unavailable store ProposeIntakeCorrection succeeded, want error")
	}
	if NewIntakeCorrectionApplier(pack, nil) == nil {
		t.Fatal("NewIntakeCorrectionApplier returned nil")
	}
}

func TestBarcodeDecodeRacingIntakeCorrection(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{BarcodeKindPayload, BarcodeKindToken} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			raceBarcodeCorrection(t, kind)
		})
	}
}

func raceBarcodeCorrection(t *testing.T, kind string) {
	t.Helper()
	env := newF7nEnv(t, &f7nPackOptions{pack: f7ePackWithCaptureMode(t, countrypack.CaptureModeBarcode)})
	tin := f7bValidTIN(t, env.pack)
	f7bSeedOpen(t, env.f7bEnv, tin)
	f7nSeedTarget(t, env)
	token := f7pPayload(t, tin, f7pValidFields())
	if kind == BarcodeKindToken {
		token = f7pIssuedPrepopulated(t, env.f7bEnv).BarcodeToken
	}
	doc := f7nCreateReceipt(t, env, tin)
	proposal := f7nDecodeRequest(t, f7nPost(t, env.handler, f7bIntake(), doc.Reference,
		`{"reason":"Wrong period","period_start":"2027-01-01"}`), http.StatusCreated)
	body := f7pBody(t, token, "")
	var decode, approval *httptest.ResponseRecorder
	query, ref := `SELECT reference FROM obligation WHERE reference=$1 FOR UPDATE`, "ob-1"
	if kind == BarcodeKindToken {
		query, ref = `SELECT reference FROM paper_document WHERE reference=$1 FOR UPDATE`, doc.Reference
	}
	storetest.RaceOnRow(t, env.st, query, ref,
		func() {
			decode = f7pPost(t, env.handler, f7bIntake(), body)
		}, func() {
			approval = f7nDecide(t, env.requests, f7nSupervisor(), proposal.Reference, `{"decision":"approve"}`)
		})
	f7pDecode(t, decode)
	f7bAssertProblem(t, approval, http.StatusConflict, "/state", "capture_started")
	f7pAssertDocumentInCapture(t, env.f7bEnv, doc.Reference, token)
}

func TestAttachmentCorrectionRechecksDocumentAfterWaiting(t *testing.T) {
	t.Parallel()
	env := newF7nEnv(t, &f7nPackOptions{pack: f7ePackWithCaptureMode(t, countrypack.CaptureModeBarcode)})
	tin := f7bValidTIN(t, env.pack)
	f7bSeedOpen(t, env.f7bEnv, tin)
	doc := f7nCreateReceipt(t, env, tin)
	body := f7nBody(t, map[string]any{
		"reason": "Correct evidence",
		"attachments": []IntakeCorrectionAttachment{{
			Code: "AUDITED_STATEMENTS", EvidenceReference: "EVID-2", Digest: strings.Repeat("b", 64),
		}},
	})
	var proposal *httptest.ResponseRecorder
	storetest.RaceOnRow(t, env.st, `SELECT reference FROM paper_document WHERE reference=$1 FOR UPDATE`, doc.Reference,
		func() {
			if _, err := env.st.Exec(t.Context(), `UPDATE paper_document SET revision=revision+1 WHERE reference=$1`, doc.Reference); err != nil {
				t.Error(err)
			}
		}, func() {
			proposal = f7nPost(t, env.handler, f7bIntake(), doc.Reference, body)
		})
	f7bAssertProblem(t, proposal, http.StatusConflict, correctionPointerDocument, "request_changed")

	request := f7nDecodeRequest(t, f7nPost(t, env.handler, f7bIntake(), doc.Reference, body), http.StatusCreated)
	payload := f7pBody(t, f7pPayload(t, tin, f7pValidFields()), "")
	var decode, approval *httptest.ResponseRecorder
	storetest.RaceOnRow(t, env.st, `SELECT reference FROM obligation WHERE reference=$1 FOR UPDATE`, "ob-1",
		func() {
			decode = f7pPost(t, env.handler, f7bIntake(), payload)
		}, func() {
			approval = f7nDecide(t, env.requests, f7nSupervisor(), request.Reference, `{"decision":"approve"}`)
		})
	f7pDecode(t, decode)
	f7bAssertProblem(t, approval, http.StatusConflict, "/state", "capture_started")
}
