package filing_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	f5dRevisionBody = `{"reason":"Correct input VAT","fields":` +
		`{"box_03_input_vat":"12000.00","box_05_net_tax_due":"12000.00"}}`
	f5dApprovalBody = `{"decision":"approve","revision":1}`
)

var f5dExpectedChanges = []f2lExpectedChange{
	{"/fields/box_03_input_vat", `"9000.00"`, `"12000.00"`, "3000.00"},
	{"/fields/box_05_net_tax_due", `"15000.00"`, `"12000.00"`, "-3000.00"},
}

type f5dFixture struct {
	t              *testing.T
	returnHandler  http.Handler
	requestHandler http.Handler
	st             *store.Store
	ref            string
}

func newF5dFixture(t *testing.T) *f5dFixture {
	t.Helper()
	returnHandler, st, ref := f2iPostedReturn(t)
	return &f5dFixture{
		t: t, returnHandler: returnHandler,
		requestHandler: filing.NewRequestHandler(st, f1iPack(t), f1iClock()),
		st:             st, ref: ref,
	}
}

func f5dRequestPath(reqRef string) string {
	return "/api/v1/filing-requests/" + reqRef
}

func (f *f5dFixture) propose() filing.RequestView {
	f.t.Helper()
	rec := f2fCall(f.t, f.requestHandler, f2gMakerA(), http.MethodPost,
		"/api/v1/returns/"+f.ref+"/revision-requests", f5dRevisionBody)
	return decodeF2fView(f.t, rec, http.StatusCreated)
}

func (f *f5dFixture) read(actor auth.Principal, reqRef string) filing.RequestView {
	f.t.Helper()
	rec := f2fCall(f.t, f.requestHandler, actor, http.MethodGet,
		f5dRequestPath(reqRef), "")
	return decodeF2fView(f.t, rec, http.StatusOK)
}

func (f *f5dFixture) decide(actor auth.Principal, reqRef, body string) *httptest.ResponseRecorder {
	f.t.Helper()
	return f2fCall(f.t, f.requestHandler, actor, http.MethodPost,
		f5dRequestPath(reqRef)+"/decision", body)
}

func f5dSnapshot(t *testing.T, st *store.Store) string {
	t.Helper()
	var snapshot string
	if err := st.QueryRow(t.Context(), `SELECT
		COALESCE((SELECT string_agg(to_jsonb(r)::text, ',' ORDER BY r.reference)
		          FROM request r), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(h)::text, ',' ORDER BY h.request, h.sequence)
		          FROM request_history h), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(v)::text, ',' ORDER BY v.id)
		          FROM request_vote v), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(v)::text, ',' ORDER BY v."return", v.version_no)
		          FROM return_version v), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(vh)::text, ',' ORDER BY vh.id)
		          FROM return_version_history vh), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(d)::text, ',' ORDER BY d."return")
		          FROM return_draft d), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(tr)::text, ',' ORDER BY tr.reference)
		          FROM tax_return tr), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(o)::text, ',' ORDER BY o.reference)
		          FROM obligation o), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(oh)::text, ',' ORDER BY oh.id)
		          FROM obligation_history oh), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(a)::text, ',' ORDER BY a."return", a.version_no)
		          FROM assessment a), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(h)::text, ',' ORDER BY h.reference)
		          FROM liability_handoff h), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(e)::text, ',' ORDER BY e.handoff, e.sequence)
		          FROM liability_handoff_entry e), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(s)::text, ',' ORDER BY s."return", s.sequence)
		          FROM return_standing s), '') || '|' ||
		COALESCE((SELECT string_agg(event_id || ':' || event_type || ':' || data::text, ',' ORDER BY event_id)
		          FROM outbox), '') || '|' ||
		COALESCE((SELECT string_agg(source || ':' || event_id, ',' ORDER BY source, event_id)
		          FROM inbox_event), '') || '|' ||
		COALESCE((SELECT last_value::text || ':' || is_called::text
		          FROM filing_notice_number_seq), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(r)::text, ',' ORDER BY r.reference)
		          FROM filing_receipt r), '')`).Scan(&snapshot); err != nil {
		t.Fatalf("read F5d snapshot: %v", err)
	}
	return snapshot
}

func f5dAssertUnchanged(t *testing.T, st *store.Store, before string) {
	t.Helper()
	if after := f5dSnapshot(t, st); after != before {
		t.Fatalf("refusal changed state:\nbefore=%s\nafter=%s", before, after)
	}
}

func f5dCountEvents(t *testing.T, st *store.Store, action string) int {
	t.Helper()
	var count int
	if err := st.QueryRow(t.Context(),
		`SELECT count(*) FROM outbox WHERE event_type = $1`,
		filing.EventType(action)).Scan(&count); err != nil {
		t.Fatalf("count %s events: %v", action, err)
	}
	return count
}

func f5dSingleEventData(t *testing.T, st *store.Store, action string) json.RawMessage {
	t.Helper()
	var raw []byte
	if err := st.QueryRow(t.Context(),
		`SELECT data FROM outbox WHERE event_type = $1 ORDER BY event_id LIMIT 1`,
		filing.EventType(action)).Scan(&raw); err != nil {
		t.Fatalf("read %s event: %v", action, err)
	}
	return raw
}

func f5dAcknowledgeLatestRequestedHandoff(t *testing.T, f *f5dFixture,
	ackAt time.Time, journal string,
) filing.Event {
	t.Helper()
	rows, err := f.st.Query(t.Context(),
		`SELECT h.reference, e.business_reference
		 FROM liability_handoff h
		 JOIN liability_handoff_entry e ON e.handoff = h.reference
		 WHERE h.reference = (
		   SELECT reference FROM liability_handoff
		   WHERE "return" = $1 AND state = 'requested'
		   ORDER BY reference DESC LIMIT 1)
		 ORDER BY e.sequence`, f.ref)
	if err != nil {
		t.Fatalf("list requested handoff entries: %v", err)
	}
	var handoffRef string
	var refs []string
	for rows.Next() {
		var ref, businessRef string
		if err := rows.Scan(&ref, &businessRef); err != nil {
			rows.Close()
			t.Fatalf("scan handoff entry: %v", err)
		}
		handoffRef = ref
		refs = append(refs, businessRef)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		t.Fatalf("iterate handoff entries: %v", err)
	}
	rows.Close()
	if handoffRef == "" || len(refs) == 0 {
		t.Fatal("no requested handoff to acknowledge")
	}
	ack := f1uAcknowledgement(t, handoffRef, refs, journal, ackAt)
	event := f1uAcknowledgementEvent(t, "f5d-ack:"+handoffRef, ack, ackAt)
	inbox := filing.NewInbox(f.st, f1iClock(),
		filing.WithInboxApply(filing.NewHandoffAcknowledgements(f1iPack(t)).Apply))
	if err := inbox.Receive(t.Context(), filing.Destination, event); err != nil {
		t.Fatalf("acknowledge handoff %s: %v", handoffRef, err)
	}
	return event
}

func TestF5dCheckerReadsOfficerRevisionDifferencesOnly(t *testing.T) {
	t.Parallel()
	f := newF5dFixture(t)
	created := f.propose()
	if len(created.Fields) != 5 {
		t.Fatalf("proposed fields = %v, want the maker's full merged content", created.Fields)
	}
	_, versionRev := f5cReturnPins(t, f.st, f.ref)
	before := f5dSnapshot(t, f.st)

	view := f.read(f1eCheckerA(), created.Reference)
	if view.Kind != filing.RequestKindOfficerRevision || view.State != "proposed" ||
		view.Version != 1 || view.VersionRevision != versionRev ||
		view.Fields != nil || view.Schedules != nil ||
		view.TaxDueChange != "-3000.00" {
		t.Fatalf("approver request view = %+v", view)
	}
	f2lAssertChanges(t, view.Changes, f5dExpectedChanges)
	f5dAssertUnchanged(t, f.st, before)
}

func TestF5dApprovalCreatesOfficerRevisionVersionAndRevisionNotice(t *testing.T) {
	t.Parallel()
	f := newF5dFixture(t)
	versionOneBefore := f2iVersionRow(t, f.st, f.ref, 1)
	created := f.propose()

	approved := decodeF2fView(t, f.decide(f1eCheckerA(), created.Reference,
		f5dApprovalBody), http.StatusOK)
	assertF2fHistoryRow(t, approved.History[1], 2, "proposed", "approved",
		"approved", "principal-checker-a")
	if approved.State != "approved" || approved.Revision != 2 ||
		approved.Fields != nil || approved.TaxDueChange != "-3000.00" {
		t.Fatalf("approved request = %+v", approved)
	}
	f2lAssertChanges(t, approved.Changes, f5dExpectedChanges)
	f5dAssertOfficerRevisionStored(t, f)
	f5dAssertSupersedeHandoff(t, f)
	if got := f5dCountEvents(t, f.st, filing.ActionFilingRevisionNotice); got != 0 {
		t.Fatalf("revision notices before acknowledgement = %d, want 0", got)
	}
	f5dAssertSecondDecisionRefused(t, f, created.Reference)

	event := f5dAcknowledgeLatestRequestedHandoff(t, f, f1iInstant.Add(10*time.Second), "JRN-000002")
	if got := f2iVersionRow(t, f.st, f.ref, 1); got != versionOneBefore {
		t.Fatalf("officer revision changed version 1:\nbefore=%s\nafter=%s",
			versionOneBefore, got)
	}
	f5dAssertVersionTwoPosted(t, f)
	f5dAssertRevisionNotice(t, f)
	f5dAssertRevisionAckRedelivered(t, f, event)
}

func f5dAssertOfficerRevisionStored(t *testing.T, f *f5dFixture) {
	t.Helper()
	var kind, state, reason, submittedBy, onBehalf string
	var prior, definitionVersion int
	if err := f.st.QueryRow(t.Context(),
		`SELECT kind, prior_version, state, definition_version, reason,
		        submitted_by, on_behalf_of
		 FROM return_version WHERE "return" = $1 AND version_no = 2`, f.ref).
		Scan(&kind, &prior, &state, &definitionVersion, &reason,
			&submittedBy, &onBehalf); err != nil {
		t.Fatalf("read officer revision version: %v", err)
	}
	if kind != filing.ReturnKindOfficerRevision || prior != 1 || state != "handed_over" ||
		definitionVersion != 1 || reason != "Correct input VAT" ||
		submittedBy != "principal-checker-a" || onBehalf != "taxpayer-000000001" {
		t.Fatalf("officer revision version = %s prior %d %s reason=%q by %s for %s",
			kind, prior, state, reason, submittedBy, onBehalf)
	}
	var outcome string
	var declared, assessed int64
	if err := f.st.QueryRow(t.Context(),
		`SELECT outcome, declared_tax_due, assessed_tax_due FROM assessment
		 WHERE "return" = $1 AND version_no = 2`, f.ref).
		Scan(&outcome, &declared, &assessed); err != nil {
		t.Fatalf("read officer revision assessment: %v", err)
	}
	if outcome != filing.AssessmentOutcomePassed || declared != 1200000 || assessed != 1200000 {
		t.Fatalf("officer revision assessment = %s %d/%d", outcome, declared, assessed)
	}
	var standing, latest int
	if err := f.st.QueryRow(t.Context(),
		`SELECT standing_version, latest_version_no FROM tax_return WHERE reference = $1`,
		f.ref).Scan(&standing, &latest); err != nil {
		t.Fatalf("read return standing pointer: %v", err)
	}
	if standing != 2 || latest != 2 {
		t.Fatalf("return standing/latest = %d/%d, want 2/2", standing, latest)
	}
}

func f5dAssertSupersedeHandoff(t *testing.T, f *f5dFixture) {
	t.Helper()
	var originalPost string
	if err := f.st.QueryRow(t.Context(),
		`SELECT e.business_reference FROM liability_handoff h
		 JOIN liability_handoff_entry e ON e.handoff = h.reference
		 WHERE h."return" = $1 AND h.cause = 'first_posting'
		   AND e.kind = 'post' AND e.version_no = 1`, f.ref).Scan(&originalPost); err != nil {
		t.Fatalf("read original posting business reference: %v", err)
	}
	var handoffRef, cause string
	if err := f.st.QueryRow(t.Context(),
		`SELECT reference, cause FROM liability_handoff
		 WHERE "return" = $1 AND cause = 'supersede'`, f.ref).
		Scan(&handoffRef, &cause); err != nil {
		t.Fatalf("read supersede handoff: %v", err)
	}
	rows, err := f.st.Query(t.Context(),
		`SELECT kind, business_reference, version_no, amount, reverses
		 FROM liability_handoff_entry WHERE handoff = $1 ORDER BY sequence`, handoffRef)
	if err != nil {
		t.Fatalf("read supersede entries: %v", err)
	}
	defer rows.Close()
	type entry struct {
		kind, businessRef, reverses string
		versionNo                   int
		amount                      int64
	}
	var entries []entry
	for rows.Next() {
		var e entry
		if err := rows.Scan(&e.kind, &e.businessRef, &e.versionNo, &e.amount,
			&e.reverses); err != nil {
			t.Fatalf("scan supersede entry: %v", err)
		}
		entries = append(entries, e)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate supersede entries: %v", err)
	}
	if len(entries) != 2 || entries[0].kind != "reverse" || entries[0].versionNo != 1 ||
		entries[0].reverses != originalPost || entries[0].amount != 1500000 ||
		entries[1].kind != "post" || entries[1].versionNo != 2 ||
		entries[1].amount != 1200000 || entries[1].reverses != "" {
		t.Fatalf("supersede entries = %+v, want reverse v1 then post v2", entries)
	}
	var standingVersion int
	var standingCause string
	if err := f.st.QueryRow(t.Context(),
		`SELECT version_no, cause FROM return_standing
		 WHERE "return" = $1 ORDER BY sequence DESC LIMIT 1`, f.ref).
		Scan(&standingVersion, &standingCause); err != nil {
		t.Fatalf("read latest standing row: %v", err)
	}
	if standingVersion != 2 || standingCause != "supersede" {
		t.Fatalf("latest standing row = v%d %s, want v2 supersede",
			standingVersion, standingCause)
	}
}

func f5dAssertSecondDecisionRefused(t *testing.T, f *f5dFixture, reqRef string) {
	t.Helper()
	before := f5dSnapshot(t, f.st)
	rec := f.decide(f2gCheckerA2(), reqRef, `{"decision":"approve"}`)
	decodeF2fProblem(t, rec, http.StatusConflict, "/request",
		string(domain.ReasonInvalidState))
	f5dAssertUnchanged(t, f.st, before)
}

func f5dAssertVersionTwoPosted(t *testing.T, f *f5dFixture) {
	t.Helper()
	var state string
	if err := f.st.QueryRow(t.Context(),
		`SELECT state FROM return_version WHERE "return" = $1 AND version_no = 2`,
		f.ref).Scan(&state); err != nil {
		t.Fatalf("read posted version state: %v", err)
	}
	if state != filing.ReturnStatePosted {
		t.Fatalf("version 2 state = %s, want posted", state)
	}
	if got := f5dCountEvents(t, f.st, filing.ActionFilingAssessmentNotice); got != 2 {
		t.Fatalf("assessment notices = %d, want 2", got)
	}
	if got := f5dCountEvents(t, f.st, filing.ActionLiabilityPosted); got != 2 {
		t.Fatalf("liability_posted events = %d, want 2", got)
	}
}

func f5dAssertRevisionNotice(t *testing.T, f *f5dFixture) {
	t.Helper()
	if got := f5dCountEvents(t, f.st, filing.ActionFilingRevisionNotice); got != 1 {
		t.Fatalf("revision notices = %d, want 1", got)
	}
	raw := f5dSingleEventData(t, f.st, filing.ActionFilingRevisionNotice)
	var payload filing.RevisionNoticePayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode revision notice: %v; data=%s", err, raw)
	}
	if payload.Schema().SchemaID != filing.SchemaFilingRevisionNotice ||
		payload.NoticeNumber == "" ||
		payload.TaxpayerReference != "taxpayer-000000001" ||
		payload.RegistrationReference != f1sRegistration ||
		payload.Obligation != "ob-1" || payload.ReturnType != "vat_monthly" ||
		payload.PeriodStart != f1sPeriodStart || payload.PeriodEnd != f1sPeriodEnd ||
		payload.Return != f.ref || payload.Version != 2 || payload.PriorVersion != 1 ||
		payload.Currency != "example" || payload.TaxDueChange != "-3000.00" {
		t.Fatalf("revision notice payload = %+v", payload)
	}
	f2lAssertChanges(t, payload.Changes, f5dExpectedChanges)
	for _, want := range []string{
		"/fields/box_03_input_vat", "9000.00", "12000.00",
		"/fields/box_05_net_tax_due", "15000.00", "tax due change -3000.00 example",
	} {
		if !strings.Contains(payload.ChangeSummary, want) {
			t.Errorf("revision notice summary %q does not list %q",
				payload.ChangeSummary, want)
		}
	}
}

func f5dAssertRevisionAckRedelivered(t *testing.T, f *f5dFixture, event filing.Event) {
	t.Helper()
	before := f5dSnapshot(t, f.st)
	inbox := filing.NewInbox(f.st, f1iClock(),
		filing.WithInboxApply(filing.NewHandoffAcknowledgements(f1iPack(t)).Apply))
	if err := inbox.Receive(t.Context(), filing.Destination, event); err != nil {
		t.Fatalf("redeliver acknowledgement: %v", err)
	}
	f5dAssertUnchanged(t, f.st, before)
	if got := f5dCountEvents(t, f.st, filing.ActionFilingRevisionNotice); got != 1 {
		t.Fatalf("revision notices after redelivery = %d, want 1", got)
	}
}

func TestF5dApprovalRefusedWhenTaxpayerAmendedAfterProposal(t *testing.T) {
	t.Parallel()
	f := newF5dFixture(t)
	created := f.propose()
	f2iStartAndEdit(t, f.returnHandler, f.ref)
	f1lDecodeVersion(t, f1lSubmit(t, f.returnHandler, f1eOwner1(), f.ref,
		`{"acknowledged_warnings":[],"confirm_supersede":true}`, "f5d-amend"),
		http.StatusCreated)
	f5dAcknowledgeLatestRequestedHandoff(t, f, f1iInstant.Add(10*time.Second), "JRN-000002")
	before := f5dSnapshot(t, f.st)

	rec := f.decide(f1eCheckerA(), created.Reference, f5dApprovalBody)
	decodeF2fProblem(t, rec, http.StatusConflict, "/version",
		string(domain.ReasonRequestChanged))
	f5dAssertUnchanged(t, f.st, before)
	var state string
	if err := f.st.QueryRow(t.Context(),
		`SELECT state FROM request WHERE reference = $1`, created.Reference).
		Scan(&state); err != nil {
		t.Fatalf("read revision request state: %v", err)
	}
	if state != filing.RequestStateProposed {
		t.Fatalf("revision request state = %s, want proposed", state)
	}
}

func TestF5dApprovalRefusalsLeaveStateUnchanged(t *testing.T) {
	t.Parallel()
	f := newF5dFixture(t)
	created := f.propose()
	before := f5dSnapshot(t, f.st)
	path := f5dRequestPath(created.Reference) + "/decision"
	legal := auth.Principal{
		ID: "principal-legal", Roles: []auth.Role{auth.RoleLegalOfficer},
		Office: "A", Offices: []auth.Office{"A"}, Segments: []string{"small"},
	}
	cases := []struct {
		name   string
		actor  auth.Principal
		body   string
		status int
		ptr    string
		reason string
	}{
		{"proposer decides", f2gMakerA(), f5dApprovalBody,
			http.StatusForbidden, "/decider", string(domain.ReasonSeparationOfDuties)},
		{"other office", f1iCheckerB(), f5dApprovalBody,
			http.StatusForbidden, "/office", string(domain.ReasonOfficeScope)},
		{"legal officer", legal, f5dApprovalBody,
			http.StatusForbidden, "/roles", string(domain.ReasonRoleMissing)},
		{"applicant", f1eOwner1(), f5dApprovalBody,
			http.StatusForbidden, "/roles", string(domain.ReasonRoleMissing)},
		{"stale revision", f1eCheckerA(), `{"decision":"approve","revision":2}`,
			http.StatusConflict, "/revision", string(domain.ReasonStaleRevision)},
		{"malformed body", f1eCheckerA(), `{`,
			http.StatusBadRequest, "", ""},
	}
	for _, tc := range cases {
		rec := f2fCall(t, f.requestHandler, tc.actor, http.MethodPost, path, tc.body)
		decodeF2fProblem(t, rec, tc.status, tc.ptr, tc.reason)
		f5dAssertUnchanged(t, f.st, before)
	}
	unauthorized := f2fCall(t, f.requestHandler, auth.Principal{}, http.MethodPost,
		path, f5dApprovalBody)
	decodeF2fProblem(t, unauthorized, http.StatusUnauthorized, "", "")
	f5dAssertUnchanged(t, f.st, before)
}

func TestF5dStaffReadsObligationRequestInScope(t *testing.T) {
	t.Parallel()
	f := newF2fFixture(t)
	f.seedObligation(f2fOpenObligation())
	created := decodeF2fView(t, f2fCall(t, f.handler, f1eOwner1(), http.MethodPost,
		"/api/v1/obligations/ob-dec/extension-requests", `{"reason":"Need time"}`),
		http.StatusCreated)
	before := f2fSnapshot(t, f.st)

	rec := f2fCall(t, f.handler, f1eCheckerA(), http.MethodGet,
		f5dRequestPath(created.Reference), "")
	view := decodeF2fView(t, rec, http.StatusOK)
	if view.Kind != filing.RequestKindExtension || view.State != filing.RequestStateProposed ||
		view.Reason != "Need time" || view.Reference != created.Reference {
		t.Fatalf("staff-read extension request = %+v", view)
	}
	if after := f2fSnapshot(t, f.st); after != before {
		t.Fatalf("staff read changed state:\nbefore=%s\nafter=%s", before, after)
	}
	otherOffice := f2fCall(t, f.handler, f1iCheckerB(), http.MethodGet,
		f5dRequestPath(created.Reference), "")
	decodeF2fProblem(t, otherOffice, http.StatusNotFound, "", "")
	if after := f2fSnapshot(t, f.st); after != before {
		t.Fatalf("out-of-scope staff read changed state:\nbefore=%s\nafter=%s",
			before, after)
	}
}

func TestF5dStaffReadRefusalsLeaveStateUnchanged(t *testing.T) {
	t.Parallel()
	f := newF5dFixture(t)
	created := f.propose()
	before := f5dSnapshot(t, f.st)
	legal := auth.Principal{
		ID: "principal-legal", Roles: []auth.Role{auth.RoleLegalOfficer},
		Office: "A", Offices: []auth.Office{"A"}, Segments: []string{"small"},
	}
	noOffice := auth.Principal{
		ID: "principal-nobody", Roles: []auth.Role{auth.RoleChecker},
	}
	cases := []struct {
		name   string
		actor  auth.Principal
		target string
		status int
		ptr    string
		reason string
	}{
		{"other applicant", f1eOwner2(), f5dRequestPath(created.Reference),
			http.StatusNotFound, "", ""},
		{"other office", f1iCheckerB(), f5dRequestPath(created.Reference),
			http.StatusNotFound, "", ""},
		{"legal officer", legal, f5dRequestPath(created.Reference),
			http.StatusForbidden, "/roles", string(domain.ReasonRoleMissing)},
		{"unassigned office", noOffice, f5dRequestPath(created.Reference),
			http.StatusForbidden, "/office", string(domain.ReasonOfficeScope)},
		{"unknown request", f1eCheckerA(), f5dRequestPath("request-missing"),
			http.StatusNotFound, "", ""},
	}
	for _, tc := range cases {
		rec := f2fCall(t, f.requestHandler, tc.actor, http.MethodGet, tc.target, "")
		decodeF2fProblem(t, rec, tc.status, tc.ptr, tc.reason)
		f5dAssertUnchanged(t, f.st, before)
	}
	unauthorized := f2fCall(t, f.requestHandler, auth.Principal{}, http.MethodGet,
		f5dRequestPath(created.Reference), "")
	decodeF2fProblem(t, unauthorized, http.StatusUnauthorized, "", "")
	f5dAssertUnchanged(t, f.st, before)
	wrongMethod := f2fCall(t, f.requestHandler, f1eCheckerA(), http.MethodPost,
		f5dRequestPath(created.Reference), "")
	if wrongMethod.Code != http.StatusMethodNotAllowed ||
		wrongMethod.Header().Get("Allow") != http.MethodGet {
		t.Fatalf("wrong method status = %d allow=%q",
			wrongMethod.Code, wrongMethod.Header().Get("Allow"))
	}
	f5dAssertUnchanged(t, f.st, before)
}
