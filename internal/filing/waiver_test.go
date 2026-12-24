package filing_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
)

func f5mMakerB() auth.Principal {
	return auth.Principal{
		ID: "principal-maker-b", Roles: []auth.Role{auth.RoleMaker},
		Office: "B", Offices: []auth.Office{"B"}, Segments: []string{"small"},
	}
}

func f5mMakerOther() auth.Principal {
	return auth.Principal{
		ID: "principal-maker-a2", Roles: []auth.Role{auth.RoleMaker},
		Office: "A", Offices: []auth.Office{"A"}, Segments: []string{"small"},
	}
}

func f5mPropose(t *testing.T, f *f2gFixture, actor auth.Principal,
	body string,
) *httptest.ResponseRecorder {
	t.Helper()
	return f2fCall(t, f.handler, actor, http.MethodPost,
		"/api/v1/obligations/ob-dec/waiver-requests", body)
}

func f5mProposeValid(t *testing.T, f *f2gFixture) filing.RequestView {
	t.Helper()
	rec := f2fCall(t, f.handler, f2gMakerA(), http.MethodPost,
		"/api/v1/obligations/ob-dec/waiver-requests",
		`{"reason":"  The registration did not carry this duty  "}`)
	return decodeF2fView(t, rec, http.StatusCreated)
}

func TestF5mMakerProposesWaiverWithoutChangingObligation(t *testing.T) {
	t.Parallel()
	f := newF2gFixture(t)
	f.seedObligation(f2fOpenObligation())
	before := f2gSnapshot(t, f.st)

	for _, tc := range []struct {
		name   string
		actor  auth.Principal
		target string
		body   string
		status int
		ptr    string
		reason string
	}{
		{"applicant", f1eOwner1(), "/api/v1/obligations/ob-dec/waiver-requests",
			`{"reason":"Waive this"}`, http.StatusForbidden, "/roles", string(domain.ReasonRoleMissing)},
		{"checker", f1eCheckerA(), "/api/v1/obligations/ob-dec/waiver-requests",
			`{"reason":"Waive this"}`, http.StatusForbidden, "/roles", string(domain.ReasonRoleMissing)},
		{"other office", f5mMakerB(), "/api/v1/obligations/ob-dec/waiver-requests",
			`{"reason":"Waive this"}`, http.StatusForbidden, "/office", string(domain.ReasonOfficeScope)},
		{"absent reason", f2gMakerA(), "/api/v1/obligations/ob-dec/waiver-requests",
			`{}`, http.StatusUnprocessableEntity, "/reason", "reason_required"},
		{"blank reason", f2gMakerA(), "/api/v1/obligations/ob-dec/waiver-requests",
			`{"reason":"   "}`, http.StatusUnprocessableEntity, "/reason", "reason_required"},
		{"long reason", f2gMakerA(), "/api/v1/obligations/ob-dec/waiver-requests",
			`{"reason":"` + strings.Repeat("x", 501) + `"}`,
			http.StatusUnprocessableEntity, "/reason", "too_long"},
		{"unknown obligation", f2gMakerA(), "/api/v1/obligations/ob-missing/waiver-requests",
			`{"reason":"Waive this"}`, http.StatusNotFound, "", ""},
		{"malformed body", f2gMakerA(), "/api/v1/obligations/ob-dec/waiver-requests",
			`{`, http.StatusBadRequest, "", ""},
	} {
		rec := f2fCall(t, f.handler, tc.actor, http.MethodPost, tc.target, tc.body)
		decodeF2fProblem(t, rec, tc.status, tc.ptr, tc.reason)
		f2gAssertUnchanged(t, f.st, before)
	}

	rec := f5mPropose(t, f, auth.Principal{}, `{"reason":"Waive this"}`)
	decodeF2fProblem(t, rec, http.StatusUnauthorized, "", "")
	rec = f2fCall(t, f.handler, f2gMakerA(), http.MethodGet,
		"/api/v1/obligations/ob-dec/waiver-requests", "")
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("wrong method status = %d allow=%q", rec.Code, rec.Header().Get("Allow"))
	}
	f2gAssertUnchanged(t, f.st, before)

	created := f5mProposeValid(t, f)
	if !strings.HasPrefix(created.Reference, "request-") || created.Kind != "waiver" ||
		created.SubjectKind != "obligation" || created.SubjectReference != "ob-dec" ||
		created.SubjectRevision != 1 || created.State != "proposed" ||
		created.ProposedBy != "principal-maker-a" || created.Office != "A" ||
		created.Reason != "The registration did not carry this duty" ||
		created.RequestedDays != 0 || created.CurrentDueDate != "" ||
		created.ProposedDueDate != "" || created.Revision != 1 || len(created.History) != 1 {
		t.Fatalf("created waiver request = %+v", created)
	}
	assertF2fHistoryRow(t, created.History[0], 1, "", "proposed", "proposed", "principal-maker-a")
	assertF2fObligationDueUnchanged(t, f.st)
	if got := countF2gEvents(t, f, filing.ActionObligationWaived); got != 0 {
		t.Fatalf("waiver events after proposal = %d, want 0", got)
	}
	if got := f2gRowCount(t, f, `SELECT count(*) FROM request WHERE reference = $1`, created.Reference); got != 1 {
		t.Fatalf("stored waiver requests = %d, want 1", got)
	}
	var schedule []byte
	var payload string
	if err := f.st.QueryRow(t.Context(),
		`SELECT schedule, payload::text FROM request WHERE reference = $1`,
		created.Reference).Scan(&schedule, &payload); err != nil {
		t.Fatalf("read waiver request: %v", err)
	}
	if payload != "{}" || !strings.Contains(string(schedule), `"checker"`) {
		t.Fatalf("waiver request payload=%s schedule=%s", payload, schedule)
	}
}

func TestF5mFiledOrClosedObligationCannotBeWaived(t *testing.T) {
	t.Parallel()
	t.Run("filed", func(t *testing.T) {
		t.Parallel()
		f := newF2gFixture(t)
		o := f2fOpenObligation()
		o.state = "filed"
		o.filedReturn = "return-1"
		f.seedObligation(o)
		before := f2gSnapshot(t, f.st)
		rec := f5mPropose(t, f, f2gMakerA(), `{"reason":"Too late"}`)
		decodeF2fProblem(t, rec, http.StatusConflict, "/obligation",
			string(domain.ReasonObligationAlreadyFiled))
		f2gAssertUnchanged(t, f.st, before)
	})
	for _, state := range []string{"cancelled", "waived"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			f := newF2gFixture(t)
			o := f2fOpenObligation()
			o.state = state
			f.seedObligation(o)
			before := f2gSnapshot(t, f.st)
			rec := f5mPropose(t, f, f2gMakerA(), `{"reason":"Should be waived"}`)
			decodeF2fProblem(t, rec, http.StatusConflict, "/obligation",
				string(domain.ReasonInvalidState))
			f2gAssertUnchanged(t, f.st, before)
		})
	}
	t.Run("stale view", func(t *testing.T) {
		t.Parallel()
		f := newF2gFixture(t)
		f.seedObligation(f2fOpenObligation())
		if _, err := f.st.Exec(t.Context(),
			`UPDATE registration_view SET view_state = $2 WHERE registration_reference = $1`,
			"typereg-a", filing.ViewStale); err != nil {
			t.Fatalf("mark view stale: %v", err)
		}
		before := f2gSnapshot(t, f.st)
		rec := f5mPropose(t, f, f2gMakerA(), `{"reason":"Should be waived"}`)
		decodeF2fProblem(t, rec, http.StatusConflict, "/registration_reference",
			string(domain.ReasonRegistrationViewNotReady))
		f2gAssertUnchanged(t, f.st, before)
	})
}

func TestF5mSecondWaiverRequestIsRefused(t *testing.T) {
	t.Parallel()
	f := newF2gFixture(t)
	f.seedObligation(f2fOpenObligation())
	created := f5mProposeValid(t, f)
	before := f2gSnapshot(t, f.st)
	rec := f5mPropose(t, f, f2gMakerA(), `{"reason":"Another waiver"}`)
	decodeF2fProblem(t, rec, http.StatusConflict, "/obligation",
		string(domain.ReasonRequestAlreadyOpen))
	f2gAssertUnchanged(t, f.st, before)

	_, err := f.st.Exec(t.Context(),
		`INSERT INTO request
		 (reference, kind, subject_kind, subject_reference, subject_revision, state,
		  proposed_by, office, payload, schedule, reason, revision)
		 VALUES ('request-direct', 'waiver', 'obligation', 'ob-dec', 1, 'proposed',
		         'principal-maker-a', 'A', '{}'::jsonb, '{}'::jsonb, 'duplicate', 1)`)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" ||
		pgErr.ConstraintName != "request_open_subject_key" {
		t.Fatalf("direct second waiver error = %v, want unique violation 23505", err)
	}
	if _, err := f.st.Exec(t.Context(),
		`UPDATE request SET state = 'sent_back' WHERE reference = $1`, created.Reference); err != nil {
		t.Fatalf("mark waiver sent back: %v", err)
	}
	before = f2gSnapshot(t, f.st)
	rec = f5mPropose(t, f, f2gMakerA(), `{"reason":"While sent back"}`)
	decodeF2fProblem(t, rec, http.StatusConflict, "/obligation",
		string(domain.ReasonRequestAlreadyOpen))
	f2gAssertUnchanged(t, f.st, before)
}

func TestF5mSecondPersonApprovesOverdueWaiverAndStopsReminders(t *testing.T) {
	t.Parallel()
	f := newF2gFixture(t)
	o := f2fOpenObligation()
	o.state = "overdue"
	o.revision = 2
	f.seedObligation(o)
	insertFilingHistory(t, f.st, f1eHistory{
		obligation: "ob-dec", sequence: 1, to: "scheduled", cause: "derived",
		actor: "registry", recorded: f2fStart,
	})
	insertFilingHistory(t, f.st, f1eHistory{
		obligation: "ob-dec", sequence: 2, from: "scheduled", to: "overdue",
		cause: "overdue", actor: "filing_scheduler", recorded: f2fStart,
	})
	created := f5mProposeValid(t, f)
	rec := f2fCall(t, f.handler, f1eCheckerA(), http.MethodPost,
		"/api/v1/filing-requests/"+created.Reference+"/decision",
		`{"decision":"approve","revision":1}`)
	view := decodeF2fView(t, rec, http.StatusOK)
	if view.State != "approved" || view.Revision != 2 || len(view.History) != 2 {
		t.Fatalf("approved waiver = %+v", view)
	}
	assertF2fHistoryRow(t, view.History[1], 2, "proposed", "approved", "approved", "principal-checker-a")
	assertF5mStoredWaiver(t, f, created.Reference)
	assertF5mTaxpayerRead(t, f)
	assertF5mDailyQuiet(t, f)
}

func assertF5mStoredWaiver(t *testing.T, f *f2gFixture, requestRef string) {
	t.Helper()
	var state, effective, extended string
	var revision int
	if err := f.st.QueryRow(t.Context(),
		`SELECT state, effective_due_date, extended_due_date, revision
		 FROM obligation WHERE reference = 'ob-dec'`).
		Scan(&state, &effective, &extended, &revision); err != nil {
		t.Fatalf("read waived obligation: %v", err)
	}
	if state != filing.ObligationWaived || effective != "2027-01-20" ||
		extended != "" || revision != 3 {
		t.Fatalf("waived obligation = %s due %s extended %q rev %d", state, effective, extended, revision)
	}
	var fromState, toState, cause, sourceEvent, actor string
	if err := f.st.QueryRow(t.Context(),
		`SELECT from_state, to_state, cause, source_event, actor
		 FROM obligation_history WHERE obligation = 'ob-dec' AND sequence = 3`).
		Scan(&fromState, &toState, &cause, &sourceEvent, &actor); err != nil {
		t.Fatalf("read waiver history: %v", err)
	}
	if fromState != "overdue" || toState != "waived" || cause != "waiver" ||
		sourceEvent != requestRef || actor != "principal-checker-a" {
		t.Fatalf("waiver history = %s->%s %s %s by %s",
			fromState, toState, cause, sourceEvent, actor)
	}
	var voter, decision string
	if err := f.st.QueryRow(t.Context(),
		`SELECT voter, decision FROM request_vote WHERE request = $1`,
		requestRef).Scan(&voter, &decision); err != nil {
		t.Fatalf("read waiver vote: %v", err)
	}
	if voter != "principal-checker-a" || decision != "approve" {
		t.Fatalf("waiver vote = %s %s", voter, decision)
	}
	assertF5mWaiverEvent(t, f)
}

func assertF5mTaxpayerRead(t *testing.T, f *f2gFixture) {
	t.Helper()
	handler := filing.NewObligationHandler(f.st, f.pack, f.clock)
	read := obligationRead(t, handler, f1eOwner1(), http.MethodGet, "/api/v1/obligations/ob-dec")
	readView := decodeObligationView(t, read)
	if readView.State != filing.ObligationWaived || len(readView.History) != 3 ||
		readView.History[2].ToState != "waived" || readView.History[2].Cause != "waiver" {
		t.Fatalf("taxpayer obligation read = %+v", readView)
	}
}

func assertF5mDailyQuiet(t *testing.T, f *f2gFixture) {
	t.Helper()
	f.clock.Set(time.Date(2027, 1, 21, 9, 0, 0, 0, time.UTC))
	before := f2gSnapshot(t, f.st)
	daily := filing.NewDaily(f.st, f.pack, f.clock)
	if err := daily.RunOverdue(t.Context()); err != nil {
		t.Fatalf("RunOverdue after waiver: %v", err)
	}
	if err := daily.RunOpen(t.Context()); err != nil {
		t.Fatalf("RunOpen after waiver: %v", err)
	}
	f2gAssertUnchanged(t, f.st, before)
	if got := countF2gEvents(t, f, filing.ActionObligationOverdue); got != 0 {
		t.Fatalf("overdue events after waiver = %d, want 0", got)
	}
	if got := countF2gEvents(t, f, filing.ActionObligationWaived); got != 1 {
		t.Fatalf("waiver events = %d, want 1", got)
	}
}

func assertF5mWaiverEvent(t *testing.T, f *f2gFixture) {
	t.Helper()
	var id, eventType, subject string
	var subjectRevision, sequence int
	var raw []byte
	if err := f.st.QueryRow(t.Context(),
		`SELECT event_id, event_type, subject, revision, sequence, data
		 FROM outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionObligationWaived)).
		Scan(&id, &eventType, &subject, &subjectRevision, &sequence, &raw); err != nil {
		t.Fatalf("read waiver event: %v", err)
	}
	if id != "obligation-waived:ob-dec:3" || eventType != filing.EventType(filing.ActionObligationWaived) ||
		subject != "typereg-a" || subjectRevision != 1 || sequence != 1 {
		t.Fatalf("waiver event envelope = %s %s %s rev=%d seq=%d",
			id, eventType, subject, subjectRevision, sequence)
	}
	var payload filing.ObligationWaivedPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode waiver payload: %v", err)
	}
	var marker struct {
		SchemaID      string `json:"schema_id"`
		SchemaVersion int    `json:"schema_version"`
	}
	if err := json.Unmarshal(raw, &marker); err != nil {
		t.Fatalf("decode waiver schema marker: %v", err)
	}
	if payload.Obligation != "ob-dec" || payload.Cause != "waiver" ||
		marker.SchemaID != "ObligationWaived" || marker.SchemaVersion != 1 {
		t.Fatalf("waiver payload = %+v marker=%+v", payload, marker)
	}
	if got := f2gRowCount(t, f, `SELECT count(*) FROM outbox`); got != 1 {
		t.Fatalf("outbox rows = %d, want 1", got)
	}
}

func TestF5mWaiverDecisionRefusalsValidationAndSeparation(t *testing.T) {
	t.Parallel()
	f := newF2gFixture(t)
	f.seedObligation(f2fOpenObligation())
	created := f5mProposeValid(t, f)
	ref := created.Reference
	path := "/api/v1/filing-requests/" + ref + "/decision"
	before := f2gSnapshot(t, f.st)
	for _, tc := range []struct {
		name   string
		actor  auth.Principal
		body   string
		status int
		ptr    string
		reason string
	}{
		{"stale revision", f1eCheckerA(), `{"decision":"approve","revision":2}`,
			http.StatusConflict, "/revision", string(domain.ReasonStaleRevision)},
		{"zero revision", f1eCheckerA(), `{"decision":"approve","revision":0}`,
			http.StatusUnprocessableEntity, "/revision", "out_of_range"},
		{"missing decision", f1eCheckerA(), `{}`,
			http.StatusUnprocessableEntity, "/decision", "required"},
		{"unknown decision", f1eCheckerA(), `{"decision":"maybe"}`,
			http.StatusUnprocessableEntity, "/decision", "unknown_code"},
		{"reject without reason", f1eCheckerA(), `{"decision":"reject"}`,
			http.StatusUnprocessableEntity, "/reason", "reason_required"},
		{"long reason", f1eCheckerA(), `{"decision":"approve","reason":"` + strings.Repeat("x", 501) + `"}`,
			http.StatusUnprocessableEntity, "/reason", "too_long"},
		{"maker lacks checker", f5mMakerOther(), `{"decision":"approve"}`,
			http.StatusForbidden, "/roles", string(domain.ReasonRoleMissing)},
		{"checker other office", f2gCheckerB(), `{"decision":"approve"}`,
			http.StatusForbidden, "/office", string(domain.ReasonOfficeScope)},
		{"applicant", f1eOwner1(), `{"decision":"approve"}`,
			http.StatusForbidden, "/roles", string(domain.ReasonRoleMissing)},
		{"malformed body", f1eCheckerA(), `{`,
			http.StatusBadRequest, "", ""},
	} {
		rec := f2fCall(t, f.handler, tc.actor, http.MethodPost, path, tc.body)
		decodeF2fProblem(t, rec, tc.status, tc.ptr, tc.reason)
		f2gAssertUnchanged(t, f.st, before)
	}
	decodeF2fProblem(t, f2fCall(t, f.handler, f1eCheckerA(), http.MethodPost,
		"/api/v1/filing-requests/request-missing/decision", `{"decision":"approve"}`),
		http.StatusNotFound, "", "")
	decodeF2fProblem(t, f2fCall(t, f.handler, auth.Principal{}, http.MethodPost,
		path, `{"decision":"approve"}`), http.StatusUnauthorized, "", "")
	rec := f2fCall(t, f.handler, f1eCheckerA(), http.MethodGet, path, "")
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("decision wrong method = %d allow=%q", rec.Code, rec.Header().Get("Allow"))
	}
	f2gAssertUnchanged(t, f.st, before)

	if _, err := f.st.Exec(t.Context(),
		`UPDATE request SET proposed_by = 'principal-checker-a' WHERE reference = $1`, ref); err != nil {
		t.Fatalf("set waiver proposer: %v", err)
	}
	before = f2gSnapshot(t, f.st)
	rec = f2fCall(t, f.handler, f1eCheckerA(), http.MethodPost, path, `{"decision":"approve"}`)
	decodeF2fProblem(t, rec, http.StatusForbidden, "/decider",
		string(domain.ReasonSeparationOfDuties))
	f2gAssertUnchanged(t, f.st, before)
}

func TestF5mWaiverRejectionAndSendBackLeaveObligationUnchanged(t *testing.T) {
	t.Parallel()
	f := newF2gFixture(t)
	f.seedObligation(f2fOpenObligation())
	created := f5mProposeValid(t, f)
	rec := f2fCall(t, f.handler, f1eCheckerA(), http.MethodPost,
		"/api/v1/filing-requests/"+created.Reference+"/decision",
		`{"decision":"reject","reason":"The duty was due"}`)
	rejected := decodeF2fView(t, rec, http.StatusOK)
	if rejected.State != "rejected" || rejected.Revision != 2 || len(rejected.History) != 2 {
		t.Fatalf("rejected waiver = %+v", rejected)
	}
	assertF2fObligationDueUnchanged(t, f.st)
	if got := countF2gEvents(t, f, filing.ActionObligationWaived); got != 0 {
		t.Fatalf("waiver events after rejection = %d, want 0", got)
	}
	if got := countF2gEvents(t, f, filing.ActionFilingExtensionDecision); got != 0 {
		t.Fatalf("extension decision events after waiver rejection = %d, want 0", got)
	}
	before := f2gSnapshot(t, f.st)
	again := f2fCall(t, f.handler, f1eCheckerA(), http.MethodPost,
		"/api/v1/filing-requests/"+created.Reference+"/decision", `{"decision":"approve"}`)
	decodeF2fProblem(t, again, http.StatusConflict, "/request",
		string(domain.ReasonInvalidState))
	f2gAssertUnchanged(t, f.st, before)

	second := f5mProposeValid(t, f)
	sentBack := decodeF2fView(t, f2fCall(t, f.handler, f1eCheckerA(), http.MethodPost,
		"/api/v1/filing-requests/"+second.Reference+"/decision",
		`{"decision":"send_back"}`), http.StatusOK)
	if sentBack.State != "sent_back" || sentBack.Revision != 2 {
		t.Fatalf("sent back waiver = %+v", sentBack)
	}
	assertF2fObligationDueUnchanged(t, f.st)
	if got := countF2gEvents(t, f, filing.ActionObligationWaived); got != 0 {
		t.Fatalf("waiver events after send back = %d, want 0", got)
	}
}

func TestF5mApprovalRefusesChangedSubjectUnlessOnlyClockMoved(t *testing.T) {
	t.Parallel()
	t.Run("filed after proposal", func(t *testing.T) {
		t.Parallel()
		f := newF2gFixture(t)
		f.seedObligation(f2fOpenObligation())
		created := f5mProposeValid(t, f)
		if _, err := f.st.Exec(t.Context(),
			`UPDATE obligation SET state = 'filed', filed_return = 'return-1', revision = revision + 1
			 WHERE reference = 'ob-dec'`); err != nil {
			t.Fatalf("mark obligation filed: %v", err)
		}
		before := f2gSnapshot(t, f.st)
		rec := f2fCall(t, f.handler, f1eCheckerA(), http.MethodPost,
			"/api/v1/filing-requests/"+created.Reference+"/decision", `{"decision":"approve"}`)
		decodeF2fProblem(t, rec, http.StatusConflict, "/obligation",
			string(domain.ReasonRequestChanged))
		f2gAssertUnchanged(t, f.st, before)
	})
	t.Run("extension moved revision", func(t *testing.T) {
		t.Parallel()
		f := newF2gFixture(t)
		f.seedObligation(f2fOpenObligation())
		insertFilingHistory(t, f.st, f1eHistory{
			obligation: "ob-dec", sequence: 1, to: "scheduled", cause: "derived",
			actor: "registry", recorded: f2fStart,
		})
		created := f5mProposeValid(t, f)
		if _, err := f.st.Exec(t.Context(),
			`UPDATE obligation SET revision = revision + 1 WHERE reference = 'ob-dec'`); err != nil {
			t.Fatalf("bump obligation revision: %v", err)
		}
		insertFilingHistory(t, f.st, f1eHistory{
			obligation: "ob-dec", sequence: 2, from: "open", to: "open",
			cause: "extension", actor: "principal-checker-a", recorded: f2fStart,
		})
		before := f2gSnapshot(t, f.st)
		rec := f2fCall(t, f.handler, f1eCheckerA(), http.MethodPost,
			"/api/v1/filing-requests/"+created.Reference+"/decision", `{"decision":"approve"}`)
		decodeF2fProblem(t, rec, http.StatusConflict, "/obligation",
			string(domain.ReasonRequestChanged))
		f2gAssertUnchanged(t, f.st, before)
	})
	t.Run("clock moved overdue", func(t *testing.T) {
		t.Parallel()
		f := newF2gFixture(t)
		f.seedObligation(f2fOpenObligation())
		insertFilingHistory(t, f.st, f1eHistory{
			obligation: "ob-dec", sequence: 1, to: "scheduled", cause: "derived",
			actor: "registry", recorded: f2fStart,
		})
		created := f5mProposeValid(t, f)
		if _, err := f.st.Exec(t.Context(),
			`UPDATE obligation SET state = 'overdue', revision = revision + 1
			 WHERE reference = 'ob-dec'`); err != nil {
			t.Fatalf("mark obligation overdue: %v", err)
		}
		insertFilingHistory(t, f.st, f1eHistory{
			obligation: "ob-dec", sequence: 2, from: "open", to: "overdue",
			cause: "overdue", actor: "filing_scheduler", recorded: f2fStart,
		})
		rec := f2fCall(t, f.handler, f1eCheckerA(), http.MethodPost,
			"/api/v1/filing-requests/"+created.Reference+"/decision", `{"decision":"approve"}`)
		view := decodeF2fView(t, rec, http.StatusOK)
		if view.State != "approved" {
			t.Fatalf("approved waiver after clock move = %+v", view)
		}
		var state string
		if err := f.st.QueryRow(t.Context(),
			`SELECT state FROM obligation WHERE reference = 'ob-dec'`).Scan(&state); err != nil {
			t.Fatalf("read waived obligation: %v", err)
		}
		if state != filing.ObligationWaived {
			t.Fatalf("obligation state = %s, want waived", state)
		}
	})
}

func TestF5mObligationWaivedPayloadSchemaID(t *testing.T) {
	t.Parallel()
	schema := (filing.ObligationWaivedPayload{}).Schema()
	if schema.SchemaID != "ObligationWaived" || schema.SchemaVersion != 1 {
		t.Fatalf("obligation_waived schema = %+v", schema)
	}
}
