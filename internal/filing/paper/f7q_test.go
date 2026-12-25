package paper

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type f7qEnv struct {
	*f7bEnv
	requests http.Handler
}

func f7qNewEnv(t *testing.T) *f7qEnv {
	t.Helper()
	env := newF7bEnv(t, nil)
	return &f7qEnv{
		f7bEnv:   env,
		requests: filing.NewRequestHandler(env.st, env.pack, env.clock),
	}
}

func f7qMaker(segments ...string) auth.Principal {
	if len(segments) == 0 {
		segments = []string{"large"}
	}
	return auth.Principal{
		ID:       "principal-maker-a",
		Roles:    []auth.Role{auth.RoleMaker},
		Office:   "A",
		Offices:  []auth.Office{"A"},
		Segments: segments,
	}
}

func f7qMakerOfficeB() auth.Principal {
	return auth.Principal{
		ID:       "principal-maker-b",
		Roles:    []auth.Role{auth.RoleMaker},
		Office:   "B",
		Offices:  []auth.Office{"B"},
		Segments: []string{"large"},
	}
}

func f7qMakerUnassigned() auth.Principal {
	return auth.Principal{
		ID:       "principal-maker-unassigned",
		Roles:    []auth.Role{auth.RoleMaker},
		Office:   "A",
		Offices:  []auth.Office{"B"},
		Segments: []string{"large"},
	}
}

func f7qChecker() auth.Principal {
	return auth.Principal{
		ID:       "principal-checker-a",
		Roles:    []auth.Role{auth.RoleChecker},
		Office:   "A",
		Offices:  []auth.Office{"A"},
		Segments: []string{"large"},
	}
}

func f7qSupervisor() auth.Principal {
	return auth.Principal{
		ID:       "principal-supervisor-a",
		Roles:    []auth.Role{auth.RoleSupervisor},
		Office:   "A",
		Offices:  []auth.Office{"A"},
		Segments: []string{"large"},
	}
}

func f7qSupervisorOfficeB() auth.Principal {
	return auth.Principal{
		ID:       "principal-supervisor-b",
		Roles:    []auth.Role{auth.RoleSupervisor},
		Office:   "B",
		Offices:  []auth.Office{"B"},
		Segments: []string{"large"},
	}
}

func f7qCall(t *testing.T, handler http.Handler, actor auth.Principal,
	method, target, body string,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(auth.WithPrincipal(t.Context(), actor),
		method, target, strings.NewReader(body))
	if body == "" {
		req.Body = http.NoBody
		req.ContentLength = 0
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func f7qCallAnonymous(t *testing.T, handler http.Handler, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, target, strings.NewReader(body))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func f7qProposeBody(tin, returnType, periodStart, reason string) string {
	return `{"tin":"` + tin + `","return_type":"` + returnType +
		`","period_start":"` + periodStart + `","reason":"` + reason + `"}`
}

func f7qDecodeRequest(t *testing.T, rec *httptest.ResponseRecorder, want int) filing.RequestView {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, want, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", got)
	}
	var view filing.RequestView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode request view: %v; body=%s", err, rec.Body.String())
	}
	return view
}

func f7qDecodeProblem(t *testing.T, rec *httptest.ResponseRecorder, want int) api.Problem {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, want, rec.Body.String())
	}
	var problem api.Problem
	if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil {
		t.Fatalf("decode problem: %v; body=%s", err, rec.Body.String())
	}
	return problem
}

func f7qSnapshot(t *testing.T, st *store.Store) string {
	t.Helper()
	var snapshot string
	if err := st.QueryRow(t.Context(),
		`SELECT
		   COALESCE((SELECT string_agg(to_jsonb(r)::text, ',' ORDER BY r.reference)
		             FROM request r), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(h)::text, ',' ORDER BY h.request, h.sequence)
		             FROM request_history h), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(v)::text, ',' ORDER BY v.id)
		             FROM request_vote v), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(w)::text, ',' ORDER BY w.request)
		             FROM electronic_filing_waiver w), '') || '|' ||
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
		t.Fatalf("read F7q snapshot: %v", err)
	}
	return snapshot
}

func f7qAssertUnchanged(t *testing.T, st *store.Store, before, what string) {
	t.Helper()
	if after := f7qSnapshot(t, st); after != before {
		t.Fatalf("%s changed stored state:\nbefore=%s\nafter=%s", what, before, after)
	}
}

func f7qAssertHistory(t *testing.T, view filing.RequestView, index int, from, to, cause, actor string) {
	t.Helper()
	if len(view.History) <= index {
		t.Fatalf("history = %+v, want row %d", view.History, index+1)
	}
	row := view.History[index]
	if row.Sequence != index+1 || row.FromState != from || row.ToState != to ||
		row.Cause != cause || row.Actor != actor || row.RecordedAt.IsZero() {
		t.Fatalf("history row %d = %+v, want %s->%s %s by %s",
			index+1, row, from, to, cause, actor)
	}
}

func f7qSeedLarge(t *testing.T, env *f7qEnv, tin string) {
	t.Helper()
	f7bSeedRegistration(t, env.st, "typereg-large", tin, "principal-owner", "A", "large")
	f7bSeedObligation(t, env.st, "ob-1", "typereg-large", "2026-12-01", "2027-01-01", "open")
}

func f7qAssertBeforeWaiverRefused(t *testing.T, env *f7qEnv, tin string) {
	t.Helper()
	before := f7qSnapshot(t, env.st)
	refused := f7bPost(t, env.handler, f7bIntake("large"), f7bValidBody(t, tin), "f7q-before-waiver")
	f7bAssertProblem(t, refused, http.StatusConflict, "/channel", "electronic_filing_required")
	f7qAssertUnchanged(t, env.st, before, "refused counter receipt before waiver")
}

func f7qProposeWaiver(t *testing.T, env *f7qEnv, tin string) filing.RequestView {
	t.Helper()
	propose := f7qCall(t, env.requests, f7qMaker(), http.MethodPost,
		filing.ElectronicFilingWaiverRequestsPath,
		f7qProposeBody(tin, "vat_monthly", "2026-12-01",
			"  Counter filing agreed for this period  "))
	created := f7qDecodeRequest(t, propose, http.StatusCreated)
	if propose.Header().Get("Location") != "/api/v1/filing-requests/"+created.Reference {
		t.Fatalf("Location = %q", propose.Header().Get("Location"))
	}
	if !strings.HasPrefix(created.Reference, "request-") ||
		created.Kind != "electronic_filing_waiver" || created.SubjectKind != "obligation" ||
		created.SubjectReference != "ob-1" || created.SubjectRevision != 1 ||
		created.State != "proposed" || created.ProposedBy != "principal-maker-a" ||
		created.Office != "A" || created.Reason != "Counter filing agreed for this period" ||
		created.ReturnType != "vat_monthly" || created.PeriodStart != "2026-12-01" ||
		created.NewDueDate != "" || created.Revision != 1 || len(created.History) != 1 {
		t.Fatalf("created electronic filing waiver request = %+v", created)
	}
	f7qAssertHistory(t, created, 0, "", "proposed", "proposed", "principal-maker-a")

	var scheduleRaw, payloadRaw []byte
	if err := env.st.QueryRow(t.Context(),
		`SELECT schedule, payload FROM request WHERE reference = $1`, created.Reference).
		Scan(&scheduleRaw, &payloadRaw); err != nil {
		t.Fatalf("read stored waiver request: %v", err)
	}
	if !strings.Contains(string(scheduleRaw), `"supervisor"`) {
		t.Fatalf("pinned schedule = %s, want a supervisor level", scheduleRaw)
	}
	var payload filing.ElectronicFilingWaiverPayload
	if err := json.Unmarshal(payloadRaw, &payload); err != nil {
		t.Fatalf("decode stored waiver payload: %v", err)
	}
	if payload.TIN != tin || payload.ReturnType != "vat_monthly" || payload.PeriodStart != "2026-12-01" {
		t.Fatalf("stored waiver payload = %+v", payload)
	}
	return created
}

func TestF7qWaiverAllowsCounterReceiptOnceAndRefusesAnotherPeriod(t *testing.T) {
	t.Parallel()
	env := f7qNewEnv(t)
	tin := f7bValidTIN(t, env.pack)
	f7qSeedLarge(t, env, tin)
	f7bSeedObligation(t, env.st, "ob-jan", "typereg-large", "2027-01-01", "2027-01-01", "open")
	f7qAssertBeforeWaiverRefused(t, env, tin)
	created := f7qProposeWaiver(t, env, tin)
	afterProposal := f7qSnapshot(t, env.st)
	stillBlocked := f7bPost(t, env.handler, f7bIntake("large"), f7bValidBody(t, tin), "f7q-unapproved")
	f7bAssertProblem(t, stillBlocked, http.StatusConflict, "/channel", "electronic_filing_required")
	f7qAssertUnchanged(t, env.st, afterProposal, "counter receipt before waiver approval")

	decisionPath := "/api/v1/filing-requests/" + created.Reference + "/decision"
	f7qAssertWaiverDecisionRefused(t, env, decisionPath, afterProposal)
	approvedRec := f7qCall(t, env.requests, f7qSupervisor(), http.MethodPost, decisionPath,
		`{"decision":"approve","revision":1}`)
	approved := f7qDecodeRequest(t, approvedRec, http.StatusOK)
	if approved.State != "approved" || approved.Revision != 2 || len(approved.History) != 2 {
		t.Fatalf("approved waiver request = %+v", approved)
	}
	f7qAssertHistory(t, approved, 1, "proposed", "approved", "approved", "principal-supervisor-a")
	f7qAssertApprovedWaiverRow(t, env, created, tin)

	acceptedRec := f7qAcceptWaivedPaper(t, env, tin, created)
	f7qAssertRetryAndSecondPeriodRefused(t, env, tin, acceptedRec)
}

func f7qAssertWaiverDecisionRefused(t *testing.T, env *f7qEnv, decisionPath, before string) {
	t.Helper()
	wrongRole := f7qCall(t, env.requests, f7qChecker(), http.MethodPost, decisionPath,
		`{"decision":"approve"}`)
	f7bAssertProblem(t, wrongRole, http.StatusForbidden, "/roles", string(domain.ReasonRoleMissing))
	f7qAssertUnchanged(t, env.st, before, "checker decision on the waiver")

	proposerDecide := f7qCall(t, env.requests, f7qMaker(), http.MethodPost, decisionPath,
		`{"decision":"approve"}`)
	f7bAssertProblem(t, proposerDecide, http.StatusForbidden, "/decider",
		string(domain.ReasonSeparationOfDuties))
	f7qAssertUnchanged(t, env.st, before, "proposer decision on the waiver")
}

func f7qAssertApprovedWaiverRow(t *testing.T, env *f7qEnv, created filing.RequestView, tin string) {
	t.Helper()
	var requestRef, obligation, registration, taxpayer, returnType, periodStart string
	var approvedAt interface{}
	var usedAt interface{}
	var usedDocument string
	if err := env.st.QueryRow(t.Context(),
		`SELECT request, obligation, registration_reference, taxpayer_reference,
		        return_type, period_start, approved_at, used_at, used_document
		 FROM electronic_filing_waiver`).
		Scan(&requestRef, &obligation, &registration, &taxpayer, &returnType,
			&periodStart, &approvedAt, &usedAt, &usedDocument); err != nil {
		t.Fatalf("read approved electronic filing waiver: %v", err)
	}
	if requestRef != created.Reference || obligation != "ob-1" ||
		registration != "typereg-large" || taxpayer != "taxpayer-"+tin ||
		returnType != "vat_monthly" || periodStart != "2026-12-01" ||
		usedAt != nil || usedDocument != "" {
		t.Fatalf("stored waiver = %s/%s/%s/%s/%s/%s used=%v/%q",
			requestRef, obligation, registration, taxpayer, returnType, periodStart,
			usedAt, usedDocument)
	}
	var obState string
	var obRevision, obHistory, outboxCount int
	if err := env.st.QueryRow(t.Context(),
		`SELECT o.state, o.revision,
		        (SELECT count(*) FROM obligation_history h WHERE h.obligation = o.reference),
		        (SELECT count(*) FROM outbox)
		 FROM obligation o WHERE o.reference = 'ob-1'`).
		Scan(&obState, &obRevision, &obHistory, &outboxCount); err != nil {
		t.Fatalf("read obligation after waiver approval: %v", err)
	}
	if obState != "open" || obRevision != 1 || obHistory != 0 || outboxCount != 0 {
		t.Fatalf("waiver approval moved obligation: state=%s rev=%d history=%d outbox=%d",
			obState, obRevision, obHistory, outboxCount)
	}
}

func f7qAcceptWaivedPaper(t *testing.T, env *f7qEnv, tin string,
	created filing.RequestView,
) *httptest.ResponseRecorder {
	t.Helper()
	acceptedRec := f7bPost(t, env.handler, f7bIntake("large"), f7bValidBody(t, tin),
		"f7q-accepted")
	accepted := f7bDecodeDocument(t, acceptedRec, http.StatusCreated)
	if accepted.RegistrationReference != "typereg-large" || accepted.Obligation != "ob-1" ||
		accepted.StampDate != f7bStampDate || accepted.Office != "A" ||
		accepted.CaptureMode != "double" || accepted.State != DocumentStateReceived ||
		accepted.ReceivedBy != "principal-intake-a" ||
		accepted.Receipt.Reference != "receipt-000001" ||
		accepted.Receipt.Kind != filing.ReceiptKindFactOfFiling ||
		accepted.Receipt.FiledOn != f7bStampDate {
		t.Fatalf("accepted paper document = %+v", accepted)
	}
	f7qAssertWaiverUsed(t, env, created, accepted)
	return acceptedRec
}

func f7qAssertWaiverUsed(t *testing.T, env *f7qEnv, created filing.RequestView,
	accepted DocumentView,
) {
	t.Helper()
	var usedDocument string
	if err := env.st.QueryRow(t.Context(),
		`SELECT used_document FROM electronic_filing_waiver WHERE request = $1`,
		created.Reference).Scan(&usedDocument); err != nil {
		t.Fatalf("read consumed waiver: %v", err)
	}
	if usedDocument != accepted.Reference {
		t.Fatalf("waiver used_document = %q, want %q", usedDocument, accepted.Reference)
	}
	var usedAtNull bool
	if err := env.st.QueryRow(t.Context(),
		`SELECT used_at IS NULL FROM electronic_filing_waiver WHERE request = $1`,
		created.Reference).Scan(&usedAtNull); err != nil {
		t.Fatalf("check waiver used timestamp: %v", err)
	}
	if usedAtNull {
		t.Fatal("used waiver has no used_at timestamp")
	}
	var obState string
	if err := env.st.QueryRow(t.Context(),
		`SELECT state FROM obligation WHERE reference = 'ob-1'`).Scan(&obState); err != nil {
		t.Fatalf("read filed obligation: %v", err)
	}
	if obState != "filed" {
		t.Fatalf("obligation state = %q, want filed", obState)
	}
}

func f7qAssertRetryAndSecondPeriodRefused(t *testing.T, env *f7qEnv, tin string,
	acceptedRec *httptest.ResponseRecorder,
) {
	t.Helper()
	afterAccepted := f7qSnapshot(t, env.st)
	retry := f7bPost(t, env.handler, f7bIntake("large"), f7bValidBody(t, tin),
		"f7q-accepted")
	f7bDecodeDocument(t, retry, http.StatusCreated)
	if strings.TrimSpace(retry.Body.String()) != strings.TrimSpace(acceptedRec.Body.String()) {
		t.Fatalf("idempotent waiver receipt reply differs: first=%s retry=%s",
			acceptedRec.Body.String(), retry.Body.String())
	}
	f7qAssertUnchanged(t, env.st, afterAccepted, "idempotent retry of the waived receipt")

	secondPeriod := f7bBody(t, tin, "vat_monthly", "2027-01-01", f7bStampDate, "A")
	second := f7bPost(t, env.handler, f7bIntake("large"), secondPeriod, "f7q-second-period")
	f7bAssertProblem(t, second, http.StatusConflict, "/channel", "electronic_filing_required")
	f7qAssertUnchanged(t, env.st, afterAccepted, "second period after the waiver was used")

	var docs, receipts int
	var janState string
	if err := env.st.QueryRow(t.Context(),
		`SELECT (SELECT count(*) FROM paper_document),
		        (SELECT count(*) FROM filing_receipt),
		        (SELECT state FROM obligation WHERE reference = 'ob-jan')`).
		Scan(&docs, &receipts, &janState); err != nil {
		t.Fatalf("read rows after second period refusal: %v", err)
	}
	if docs != 1 || receipts != 1 || janState != "open" {
		t.Fatalf("after refusal = documents %d receipts %d Jan %s, want 1/1/open",
			docs, receipts, janState)
	}
}

func TestF7qProposalValidationAuthorizationAndDuplicates(t *testing.T) {
	t.Parallel()
	env := f7qNewEnv(t)
	tin := f7bValidTIN(t, env.pack)
	f7qSeedLarge(t, env, tin)
	before := f7qSnapshot(t, env.st)
	path := "/api/v1/electronic-filing-waiver-requests"

	valid := f7qProposeBody(tin, "vat_monthly", "2026-12-01", "Counter filing agreed")
	for _, tc := range []struct {
		name    string
		actor   auth.Principal
		body    string
		status  int
		pointer string
		reason  string
	}{
		{"applicant", f7bApplicant(), valid, http.StatusForbidden, "/roles", "role_missing"},
		{"intake officer", f7bIntake("large"), valid, http.StatusForbidden, "/roles", "role_missing"},
		{"checker", f7qChecker(), valid, http.StatusForbidden, "/roles", "role_missing"},
		{"other office", f7qMakerOfficeB(), valid, http.StatusForbidden, "/office", "office_scope"},
		{"out of segment", f7qMaker("small"), valid, http.StatusForbidden, "/office", "office_scope"},
		{"unassigned office", f7qMakerUnassigned(), valid, http.StatusForbidden, "/office", "office_scope"},
		{"missing reason", f7qMaker(), f7qProposeBody(tin, "vat_monthly", "2026-12-01", ""), http.StatusUnprocessableEntity, "/reason", "reason_required"},
		{"blank reason", f7qMaker(), `{"tin":"` + tin + `","return_type":"vat_monthly","period_start":"2026-12-01","reason":"   "}`, http.StatusUnprocessableEntity, "/reason", "reason_required"},
		{"long reason", f7qMaker(), f7qProposeBody(tin, "vat_monthly", "2026-12-01", strings.Repeat("x", 501)), http.StatusUnprocessableEntity, "/reason", "too_long"},
		{"missing tin", f7qMaker(), f7qProposeBody("", "vat_monthly", "2026-12-01", "Reason"), http.StatusUnprocessableEntity, "/tin", "required"},
		{"malformed tin", f7qMaker(), f7qProposeBody("123", "vat_monthly", "2026-12-01", "Reason"), http.StatusUnprocessableEntity, "/tin", "invalid_tin"},
		{"missing return type", f7qMaker(), f7qProposeBody(tin, "", "2026-12-01", "Reason"), http.StatusUnprocessableEntity, "/return_type", "required"},
		{"unknown return type", f7qMaker(), f7qProposeBody(tin, "unknown_form", "2026-12-01", "Reason"), http.StatusUnprocessableEntity, "/return_type", "unknown_code"},
		{"missing period", f7qMaker(), f7qProposeBody(tin, "vat_monthly", "", "Reason"), http.StatusUnprocessableEntity, "/period_start", "required"},
		{"malformed period", f7qMaker(), f7qProposeBody(tin, "vat_monthly", "2026-13-01", "Reason"), http.StatusUnprocessableEntity, "/period_start", "invalid_format"},
		{"unpadded period", f7qMaker(), f7qProposeBody(tin, "vat_monthly", "2026-1-01", "Reason"), http.StatusUnprocessableEntity, "/period_start", "invalid_format"},
		{"missing obligation", f7qMaker(), f7qProposeBody(tin, "vat_monthly", "2026-10-01", "Reason"), http.StatusNotFound, "", ""},
		{"malformed body", f7qMaker(), "{", http.StatusBadRequest, "", ""},
	} {
		rec := f7qCall(t, env.requests, tc.actor, http.MethodPost, path, tc.body)
		f7bAssertProblem(t, rec, tc.status, tc.pointer, tc.reason)
		f7qAssertUnchanged(t, env.st, before, tc.name)
	}
	anonymous := f7qCallAnonymous(t, env.requests, http.MethodPost, path, valid)
	f7bAssertProblem(t, anonymous, http.StatusUnauthorized, "", "")
	f7qAssertUnchanged(t, env.st, before, "anonymous proposal")

	combined := f7qCall(t, env.requests, f7qMaker(), http.MethodPost, path, `{}`)
	problem := f7qDecodeProblem(t, combined, http.StatusUnprocessableEntity)
	wantIssues := map[string]string{
		"/tin": "required", "/return_type": "required",
		"/period_start": "required", "/reason": "reason_required",
	}
	if len(problem.Errors) != len(wantIssues) {
		t.Fatalf("combined validation errors = %+v, want %d issues", problem.Errors, len(wantIssues))
	}
	for _, issue := range problem.Errors {
		if wantIssues[issue.Pointer] != issue.Reason || issue.Detail == "" {
			t.Fatalf("combined issue = %+v, want %v", issue, wantIssues)
		}
		delete(wantIssues, issue.Pointer)
	}
	if len(wantIssues) != 0 {
		t.Fatalf("combined validation missed issues %v", wantIssues)
	}
	f7qAssertUnchanged(t, env.st, before, "combined validation refusal")

	wrongMethod := f7qCall(t, env.requests, f7qMaker(), http.MethodGet, path, "")
	if wrongMethod.Code != http.StatusMethodNotAllowed || wrongMethod.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("GET electronic waiver requests = %d Allow %q",
			wrongMethod.Code, wrongMethod.Header().Get("Allow"))
	}
	f7qAssertUnchanged(t, env.st, before, "wrong method on waiver requests")

	created := f7qDecodeRequest(t, f7qCall(t, env.requests, f7qMaker(), http.MethodPost,
		path, valid), http.StatusCreated)
	afterProposal := f7qSnapshot(t, env.st)
	duplicate := f7qCall(t, env.requests, f7qMaker(), http.MethodPost, path, valid)
	f7bAssertProblem(t, duplicate, http.StatusConflict, "/obligation",
		string(domain.ReasonRequestAlreadyOpen))
	f7qAssertUnchanged(t, env.st, afterProposal, "duplicate open waiver request")

	work := f7qCall(t, env.requests, f7qSupervisor(), http.MethodGet,
		"/api/v1/filing-work?kind=electronic_filing_waiver", "")
	if work.Code != http.StatusOK {
		t.Fatalf("work list status = %d; body=%s", work.Code, work.Body.String())
	}
	var items []filing.WorkItem
	if err := json.Unmarshal(work.Body.Bytes(), &items); err != nil {
		t.Fatalf("decode work list: %v; body=%s", err, work.Body.String())
	}
	if len(items) != 1 || items[0].Reference != created.Reference ||
		items[0].Kind != "electronic_filing_waiver" || !items[0].MayDecide {
		t.Fatalf("work list = %+v, want the proposed electronic filing waiver", items)
	}
	f7qAssertUnchanged(t, env.st, afterProposal, "reading the waiver work list")

	f7bSeedRegistration(t, env.st, "typereg-b", tin, "principal-owner-b", "B", "large")
	f7bSeedObligation(t, env.st, "ob-other-office", "typereg-b", "2026-09-01", "2026-10-01", "open")
	otherBefore := f7qSnapshot(t, env.st)
	otherOffice := f7qCall(t, env.requests, f7qMaker(), http.MethodPost, path,
		f7qProposeBody(tin, "vat_monthly", "2026-09-01", "Other office"))
	f7bAssertProblem(t, otherOffice, http.StatusForbidden, "/office",
		string(domain.ReasonOfficeScope))
	f7qAssertUnchanged(t, env.st, otherBefore, "proposal for another office's obligation")
}

func TestF7qProposalRefusesClosedObligationsAndStaleView(t *testing.T) {
	t.Parallel()
	env := f7qNewEnv(t)
	tin := f7bValidTIN(t, env.pack)
	f7bSeedRegistration(t, env.st, "typereg-large", tin, "principal-owner-filed", "A", "large")
	f7bSeedObligation(t, env.st, "ob-filed", "typereg-large", "2026-11-01", "2026-12-01", "filed")
	f7bSeedObligation(t, env.st, "ob-cancelled", "typereg-large", "2026-10-01", "2026-11-01", "cancelled")
	f7bSeedObligation(t, env.st, "ob-waived", "typereg-large", "2026-09-01", "2026-10-01", "waived")
	f7bSeedObligation(t, env.st, "ob-1", "typereg-large", "2026-12-01", "2027-01-01", "open")
	if _, err := env.st.Exec(t.Context(),
		`UPDATE obligation SET filed_return = 'return-1' WHERE reference = 'ob-filed'`); err != nil {
		t.Fatalf("mark filed obligation return: %v", err)
	}
	path := "/api/v1/electronic-filing-waiver-requests"
	before := f7qSnapshot(t, env.st)
	for _, tc := range []struct {
		name, period, pointer, reason string
	}{
		{"filed", "2026-11-01", "/obligation", string(domain.ReasonObligationAlreadyFiled)},
		{"cancelled", "2026-10-01", "/obligation", string(domain.ReasonInvalidState)},
		{"waived", "2026-09-01", "/obligation", string(domain.ReasonInvalidState)},
	} {
		rec := f7qCall(t, env.requests, f7qMaker(), http.MethodPost, path,
			f7qProposeBody(tin, "vat_monthly", tc.period, "Reason"))
		f7bAssertProblem(t, rec, http.StatusConflict, tc.pointer, tc.reason)
		f7qAssertUnchanged(t, env.st, before, tc.name+" obligation proposal")
	}
	if _, err := env.st.Exec(t.Context(),
		`UPDATE registration_view SET view_state = $2 WHERE registration_reference = $1`,
		"typereg-large", filing.ViewStale); err != nil {
		t.Fatalf("mark registration view stale: %v", err)
	}
	staleBefore := f7qSnapshot(t, env.st)
	rec := f7qCall(t, env.requests, f7qMaker(), http.MethodPost, path,
		f7qProposeBody(tin, "vat_monthly", "2026-12-01", "Reason"))
	f7bAssertProblem(t, rec, http.StatusConflict, "/registration_reference",
		string(domain.ReasonRegistrationViewNotReady))
	f7qAssertUnchanged(t, env.st, staleBefore, "stale view waiver proposal")
}

func TestF7qDecisionRulesAndSubjectChange(t *testing.T) {
	t.Parallel()
	env := f7qNewEnv(t)
	tin := f7bValidTIN(t, env.pack)
	f7qSeedLarge(t, env, tin)
	path := "/api/v1/electronic-filing-waiver-requests"
	valid := f7qProposeBody(tin, "vat_monthly", "2026-12-01", "Counter filing agreed")
	created := f7qDecodeRequest(t, f7qCall(t, env.requests, f7qMaker(), http.MethodPost,
		path, valid), http.StatusCreated)
	decisionPath := "/api/v1/filing-requests/" + created.Reference + "/decision"
	before := f7qSnapshot(t, env.st)

	for _, tc := range []struct {
		name    string
		actor   auth.Principal
		body    string
		status  int
		pointer string
		reason  string
	}{
		{"applicant", f7bApplicant(), `{"decision":"approve"}`, http.StatusForbidden, "/roles", "role_missing"},
		{"checker", f7qChecker(), `{"decision":"approve"}`, http.StatusForbidden, "/roles", "role_missing"},
		{"other office", f7qSupervisorOfficeB(), `{"decision":"approve"}`, http.StatusForbidden, "/office", "office_scope"},
		{"proposer", f7qMaker(), `{"decision":"approve"}`, http.StatusForbidden, "/decider", "separation_of_duties"},
		{"malformed body", f7qSupervisor(), "{", http.StatusBadRequest, "", ""},
		{"unknown decision", f7qSupervisor(), `{"decision":"maybe"}`, http.StatusUnprocessableEntity, "/decision", "unknown_code"},
		{"reject without reason", f7qSupervisor(), `{"decision":"reject"}`, http.StatusUnprocessableEntity, "/reason", "reason_required"},
		{"stale revision", f7qSupervisor(), `{"decision":"approve","revision":99}`, http.StatusConflict, "/revision", "stale_revision"},
	} {
		rec := f7qCall(t, env.requests, tc.actor, http.MethodPost, decisionPath, tc.body)
		f7bAssertProblem(t, rec, tc.status, tc.pointer, tc.reason)
		f7qAssertUnchanged(t, env.st, before, tc.name+" decision")
	}
	anonymous := f7qCallAnonymous(t, env.requests, http.MethodPost, decisionPath,
		`{"decision":"approve"}`)
	f7bAssertProblem(t, anonymous, http.StatusUnauthorized, "", "")
	f7qAssertUnchanged(t, env.st, before, "anonymous decision")
	missing := f7qCall(t, env.requests, f7qSupervisor(), http.MethodPost,
		"/api/v1/filing-requests/request-missing/decision", `{"decision":"approve"}`)
	f7bAssertProblem(t, missing, http.StatusNotFound, "", "")
	f7qAssertUnchanged(t, env.st, before, "missing waiver request decision")

	rejected := f7qDecodeRequest(t, f7qCall(t, env.requests, f7qSupervisor(),
		http.MethodPost, decisionPath, `{"decision":"reject","reason":"Not justified"}`),
		http.StatusOK)
	if rejected.State != "rejected" || rejected.Revision != 2 || len(rejected.History) != 2 {
		t.Fatalf("rejected waiver request = %+v", rejected)
	}
	f7qAssertHistory(t, rejected, 1, "proposed", "rejected", "rejected", "principal-supervisor-a")
	var waivers int
	if err := env.st.QueryRow(t.Context(),
		`SELECT count(*) FROM electronic_filing_waiver`).Scan(&waivers); err != nil {
		t.Fatalf("count waivers after rejection: %v", err)
	}
	if waivers != 0 {
		t.Fatalf("waivers after rejection = %d, want 0", waivers)
	}

	second := f7qDecodeRequest(t, f7qCall(t, env.requests, f7qMaker(), http.MethodPost,
		path, valid), http.StatusCreated)
	approved := f7qDecodeRequest(t, f7qCall(t, env.requests, f7qSupervisor(),
		http.MethodPost, "/api/v1/filing-requests/"+second.Reference+"/decision",
		`{"decision":"approve"}`), http.StatusOK)
	if approved.State != "approved" || approved.Revision != 2 {
		t.Fatalf("approved waiver request = %+v", approved)
	}

	f7bSeedObligation(t, env.st, "ob-jan", "typereg-large", "2027-01-01", "2027-01-01", "open")
	third := f7qDecodeRequest(t, f7qCall(t, env.requests, f7qMaker(), http.MethodPost,
		path, f7qProposeBody(tin, "vat_monthly", "2027-01-01", "Second period")),
		http.StatusCreated)
	if _, err := env.st.Exec(t.Context(),
		`UPDATE obligation SET state = 'filed', revision = revision + 1
		 WHERE reference = 'ob-jan'`); err != nil {
		t.Fatalf("change waiver subject obligation: %v", err)
	}
	changedBefore := f7qSnapshot(t, env.st)
	changed := f7qCall(t, env.requests, f7qSupervisor(), http.MethodPost,
		"/api/v1/filing-requests/"+third.Reference+"/decision", `{"decision":"approve"}`)
	f7bAssertProblem(t, changed, http.StatusConflict, "/obligation",
		string(domain.ReasonRequestChanged))
	f7qAssertUnchanged(t, env.st, changedBefore, "approval after subject changed")
	var janWaivers, janVotes int
	if err := env.st.QueryRow(t.Context(),
		`SELECT (SELECT count(*) FROM electronic_filing_waiver WHERE obligation = 'ob-jan'),
		        (SELECT count(*) FROM request_vote WHERE request = $1)`,
		third.Reference).Scan(&janWaivers, &janVotes); err != nil {
		t.Fatalf("read rows after subject change refusal: %v", err)
	}
	if janWaivers != 0 || janVotes != 0 {
		t.Fatalf("after subject change refusal = waivers %d votes %d, want 0/0",
			janWaivers, janVotes)
	}
}
