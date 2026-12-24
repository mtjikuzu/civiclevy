package filing_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/approval"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type f2gFixture struct {
	*f2fFixture
}

func newF2gFixture(t *testing.T) *f2gFixture {
	t.Helper()
	return &f2gFixture{f2fFixture: newF2fFixture(t)}
}

func (f *f2gFixture) propose() filing.RequestView {
	f.t.Helper()
	rec := f2fCall(f.t, f.handler, f1eOwner1(), http.MethodPost,
		"/api/v1/obligations/ob-dec/extension-requests",
		`{"reason":"Additional time"}`)
	return decodeF2fView(f.t, rec, http.StatusCreated)
}

func (f *f2gFixture) decide(actor auth.Principal, ref, body string) *httptest.ResponseRecorder {
	f.t.Helper()
	return f2fCall(f.t, f.handler, actor, http.MethodPost,
		"/api/v1/filing-requests/"+ref+"/decision", body)
}

func f2gSnapshot(t *testing.T, st *store.Store) string {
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
		   COALESCE((SELECT string_agg(to_jsonb(c)::text, ',' ORDER BY c.request, c.principal)
		             FROM request_contributor c), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(o)::text, ',' ORDER BY o.reference)
		             FROM obligation o), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(h)::text, ',' ORDER BY h.obligation, h.sequence)
		             FROM obligation_history h), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(e)::text, ',' ORDER BY e.request)
		             FROM obligation_extension e), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(ob)::text, ',' ORDER BY ob.event_id)
		             FROM outbox ob), '')`).Scan(&snapshot); err != nil {
		t.Fatalf("snapshot decision state: %v", err)
	}
	return snapshot
}

func f2gAssertUnchanged(t *testing.T, st *store.Store, before string) {
	t.Helper()
	if after := f2gSnapshot(t, st); after != before {
		t.Fatalf("refusal changed decision state:\nbefore=%s\nafter=%s", before, after)
	}
}

func f2gCheckerA2() auth.Principal {
	return auth.Principal{
		ID: "principal-checker-a2", Roles: []auth.Role{auth.RoleChecker},
		Office: "A", Offices: []auth.Office{"A"}, Segments: []string{"small"},
	}
}

func f2gMakerA() auth.Principal {
	return auth.Principal{
		ID: "principal-maker-a", Roles: []auth.Role{auth.RoleMaker},
		Office: "A", Offices: []auth.Office{"A"}, Segments: []string{"small"},
	}
}

func f2gSupervisorA() auth.Principal {
	return auth.Principal{
		ID: "principal-supervisor-a", Roles: []auth.Role{auth.RoleSupervisor},
		Office: "A", Offices: []auth.Office{"A"}, Segments: []string{"small"},
	}
}

func f2gCheckerB() auth.Principal {
	return auth.Principal{
		ID: "principal-checker-b", Roles: []auth.Role{auth.RoleChecker},
		Office: "B", Offices: []auth.Office{"B"}, Segments: []string{"small"},
	}
}

func TestF2gCheckerApprovesExtensionAndMovesDueDate(t *testing.T) {
	t.Parallel()
	f := newF2gFixture(t)
	f.seedObligation(f2fOpenObligation())
	created := f.propose()
	rec := f.decide(f1eCheckerA(), created.Reference, `{"decision":"approve","revision":1}`)
	view := decodeF2fView(t, rec, http.StatusOK)
	if view.State != "approved" || view.Revision != 2 || len(view.History) != 2 {
		t.Fatalf("approved request = %+v", view)
	}
	assertF2fHistoryRow(t, view.History[1], 2, "proposed", "approved", "approved", "principal-checker-a")

	assertF2gObligationApproved(t, f)
	assertF2gExtensionAndVoteStored(t, f, created.Reference)
	assertF2gApprovalEvents(t, f, created.Reference)
}

func assertF2gObligationApproved(t *testing.T, f *f2gFixture) {
	t.Helper()
	handler := filing.NewObligationHandler(f.st, f.pack, f.clock)
	rec := obligationRead(t, handler, f1eOwner1(), http.MethodGet, "/api/v1/obligations/ob-dec")
	view := decodeObligationView(t, rec)
	if view.State != filing.ObligationOpen || !view.Extended || view.ExtensionsUsed != 1 ||
		view.EffectiveDueDate != "2027-02-19" || view.ExtendedDueDate != "2027-02-19" ||
		view.StatutoryDueDate != "2027-01-20" {
		t.Fatalf("obligation after approval = %+v", view)
	}
}

func assertF2gExtensionAndVoteStored(t *testing.T, f *f2gFixture, requestRef string) {
	t.Helper()
	var obligation, previous, next string
	var recorded time.Time
	if err := f.st.QueryRow(t.Context(),
		`SELECT obligation, previous_due_date, new_due_date, recorded_at
		 FROM obligation_extension WHERE request = $1`, requestRef).
		Scan(&obligation, &previous, &next, &recorded); err != nil {
		t.Fatalf("read obligation extension: %v", err)
	}
	if obligation != "ob-dec" || previous != "2027-01-20" || next != "2027-02-19" ||
		!recorded.Equal(f2fStart) {
		t.Fatalf("extension row = %s %s->%s at %s", obligation, previous, next, recorded)
	}
	var level int
	var voter, decision, reason string
	if err := f.st.QueryRow(t.Context(),
		`SELECT level, voter, decision, reason FROM request_vote WHERE request = $1`,
		requestRef).Scan(&level, &voter, &decision, &reason); err != nil {
		t.Fatalf("read request vote: %v", err)
	}
	if level != 1 || voter != "principal-checker-a" || decision != "approve" || reason != "" {
		t.Fatalf("vote = level %d %s %s %q", level, voter, decision, reason)
	}
	var fromState, toState, cause string
	if err := f.st.QueryRow(t.Context(),
		`SELECT from_state, to_state, cause FROM obligation_history
		 WHERE obligation = 'ob-dec' ORDER BY sequence DESC LIMIT 1`).
		Scan(&fromState, &toState, &cause); err != nil {
		t.Fatalf("read obligation history: %v", err)
	}
	if fromState != "open" || toState != "open" || cause != "extension" {
		t.Fatalf("extension history = %s->%s %s", fromState, toState, cause)
	}
}

func assertF2gApprovalEvents(t *testing.T, f *f2gFixture, requestRef string) {
	t.Helper()
	var dueRaw, decisionRaw []byte
	if err := f.st.QueryRow(t.Context(),
		`SELECT data FROM outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionObligationDueDateChanged)).Scan(&dueRaw); err != nil {
		t.Fatalf("read due date event: %v", err)
	}
	if err := f.st.QueryRow(t.Context(),
		`SELECT data FROM outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionFilingExtensionDecision)).Scan(&decisionRaw); err != nil {
		t.Fatalf("read decision event: %v", err)
	}
	var due filing.ObligationDueDateChangedPayload
	if err := json.Unmarshal(dueRaw, &due); err != nil {
		t.Fatalf("decode due date payload: %v", err)
	}
	if due.Obligation != "ob-dec" || due.PreviousDueDate != "2027-01-20" ||
		due.NewDueDate != "2027-02-19" || due.Cause != "extension" {
		t.Fatalf("due date payload = %+v", due)
	}
	var decision filing.ExtensionDecisionPayload
	if err := json.Unmarshal(decisionRaw, &decision); err != nil {
		t.Fatalf("decode decision payload: %v", err)
	}
	if decision.Request != requestRef || decision.Obligation != "ob-dec" ||
		decision.RegistrationReference != "typereg-a" ||
		decision.TaxpayerReference != "taxpayer-000000001" ||
		decision.ReturnType != "vat_monthly" || decision.PeriodStart != "2026-12-15" ||
		decision.PeriodEnd != "2027-01-15" || decision.Decision != "approved" ||
		decision.PreviousDueDate != "2027-01-20" || decision.NewDueDate != "2027-02-19" {
		t.Fatalf("decision payload = %+v", decision)
	}
	if got := countF2gEvents(t, f, filing.ActionFilingExtensionDecision); got != 1 {
		t.Fatalf("decision events = %d, want 1", got)
	}
}

func countF2gEvents(t *testing.T, f *f2gFixture, action string) int {
	t.Helper()
	var count int
	if err := f.st.QueryRow(t.Context(),
		`SELECT count(*) FROM outbox WHERE event_type = $1`,
		filing.EventType(action)).Scan(&count); err != nil {
		t.Fatalf("count %s events: %v", action, err)
	}
	return count
}

func TestF2gSeparationOfDutiesAndDatabaseTrigger(t *testing.T) {
	t.Parallel()
	t.Run("contributor refused by service and trigger", func(t *testing.T) {
		t.Parallel()
		f := newF2gFixture(t)
		f.seedObligation(f2fOpenObligation())
		created := f.propose()
		if _, err := f.st.Exec(t.Context(),
			`INSERT INTO request_contributor (request, principal) VALUES ($1, $2)`,
			created.Reference, "principal-checker-a"); err != nil {
			t.Fatalf("seed contributor: %v", err)
		}
		before := f2gSnapshot(t, f.st)
		rec := f.decide(f1eCheckerA(), created.Reference, `{"decision":"approve"}`)
		decodeF2fProblem(t, rec, http.StatusForbidden, "/decider",
			string(domain.ReasonSeparationOfDuties))
		f2gAssertUnchanged(t, f.st, before)
		assertF2gDirectVoteRefused(t, f, created.Reference, "principal-checker-a")
	})
	t.Run("proposer refused by service and trigger", func(t *testing.T) {
		t.Parallel()
		f := newF2gFixture(t)
		f.seedObligation(f2fOpenObligation())
		ref := f.seedRequestAs("request-proposer", "principal-checker-a")
		before := f2gSnapshot(t, f.st)
		rec := f.decide(f1eCheckerA(), ref, `{"decision":"approve"}`)
		decodeF2fProblem(t, rec, http.StatusForbidden, "/decider",
			string(domain.ReasonSeparationOfDuties))
		f2gAssertUnchanged(t, f.st, before)
		assertF2gDirectVoteRefused(t, f, ref, "principal-checker-a")
	})
}

func (f *f2gFixture) seedRequestAs(ref, proposedBy string) string {
	f.t.Helper()
	payload := `{"requested_days":30,"current_due_date":"2027-01-20","proposed_due_date":"2027-02-19"}`
	schedule := `{"chain":[{"role":"checker","minimum":1}]}`
	if _, err := f.st.Exec(f.t.Context(),
		`INSERT INTO request
		 (reference, kind, subject_kind, subject_reference, subject_revision, state,
		  proposed_by, office, payload, schedule, reason, revision)
		 VALUES ($1, 'extension', 'obligation', 'ob-dec', 1, 'proposed', $2, 'A',
		         $3::jsonb, $4::jsonb, 'Need time', 1)`,
		ref, proposedBy, payload, schedule); err != nil {
		f.t.Fatalf("seed request %s: %v", ref, err)
	}
	return ref
}

func assertF2gDirectVoteRefused(t *testing.T, f *f2gFixture, requestRef, voter string) {
	t.Helper()
	_, err := f.st.Exec(t.Context(),
		`INSERT INTO request_vote (request, level, voter, decision, reason, recorded_at)
		 VALUES ($1, 1, $2, 'approve', '', now())`, requestRef, voter)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
		t.Fatalf("direct vote error = %v, want check violation 23514", err)
	}
}

func TestF2gChangedObligationRefusesApproval(t *testing.T) {
	t.Parallel()
	f := newF2gFixture(t)
	f.seedObligation(f2fOpenObligation())
	created := f.propose()
	if _, err := f.st.Exec(t.Context(),
		`UPDATE obligation SET state = 'filed', filed_return = 'return-1', revision = revision + 1
		 WHERE reference = 'ob-dec'`); err != nil {
		t.Fatalf("mark obligation filed: %v", err)
	}
	before := f2gSnapshot(t, f.st)
	rec := f.decide(f1eCheckerA(), created.Reference, `{"decision":"approve"}`)
	decodeF2fProblem(t, rec, http.StatusConflict, "/obligation",
		string(domain.ReasonRequestChanged))
	f2gAssertUnchanged(t, f.st, before)
}

func TestF2gRevisionChangeOutsideClockRefusesApproval(t *testing.T) {
	t.Parallel()
	f := newF2gFixture(t)
	f.seedObligation(f2fOpenObligation())
	created := f.propose()
	if _, err := f.st.Exec(t.Context(),
		`UPDATE obligation SET revision = revision + 1 WHERE reference = 'ob-dec'`); err != nil {
		t.Fatalf("bump obligation revision: %v", err)
	}
	before := f2gSnapshot(t, f.st)
	rec := f.decide(f1eCheckerA(), created.Reference, `{"decision":"approve"}`)
	decodeF2fProblem(t, rec, http.StatusConflict, "/obligation",
		string(domain.ReasonRequestChanged))
	f2gAssertUnchanged(t, f.st, before)
}

func TestF2gMalformedStoredPayloadAndMissingSubjectFailCleanly(t *testing.T) {
	t.Parallel()
	f := newF2gFixture(t)
	f.seedObligation(f2fOpenObligation())
	badPayload := f.seedRequestAs("request-bad-payload", "principal-owner")
	if _, err := f.st.Exec(t.Context(),
		`UPDATE request SET payload =
		   '{"requested_days":30,"current_due_date":"2027-01-20","proposed_due_date":"not-a-day"}'::jsonb
		 WHERE reference = $1`, badPayload); err != nil {
		t.Fatalf("set invalid payload: %v", err)
	}
	before := f2gSnapshot(t, f.st)
	rec := f.decide(f1eCheckerA(), badPayload, `{"decision":"approve"}`)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("invalid proposed due date status = %d body=%s", rec.Code, rec.Body.String())
	}
	f2gAssertUnchanged(t, f.st, before)
	if _, err := f.st.Exec(t.Context(),
		`UPDATE request SET subject_reference = 'ob-missing' WHERE reference = $1`, badPayload); err != nil {
		t.Fatalf("set missing subject: %v", err)
	}
	decodeF2fProblem(t, f.decide(f1eCheckerA(), badPayload, `{"decision":"approve"}`),
		http.StatusNotFound, "", "")
}

func TestF2gOverdueObligationReturnsToOpenAndStaysQuiet(t *testing.T) {
	t.Parallel()
	f := newF2gFixture(t)
	f.seedObligation(f2fOpenObligation())
	insertFilingHistory(t, f.st, f1eHistory{
		obligation: "ob-dec", sequence: 1, to: "scheduled", cause: "derived",
		actor: "registry", recorded: f2fStart,
	})
	created := f.propose()
	if _, err := f.st.Exec(t.Context(),
		`UPDATE obligation SET state = 'overdue', revision = revision + 1
		 WHERE reference = 'ob-dec'`); err != nil {
		t.Fatalf("mark obligation overdue: %v", err)
	}
	insertFilingHistory(t, f.st, f1eHistory{
		obligation: "ob-dec", sequence: 2, from: "open", to: "overdue", cause: "overdue",
		actor: "filing_scheduler", recorded: f2fStart,
	})
	f.clock.Set(time.Date(2027, 1, 21, 9, 0, 0, 0, time.UTC))
	rec := f.decide(f1eCheckerA(), created.Reference, `{"decision":"approve"}`)
	view := decodeF2fView(t, rec, http.StatusOK)
	if view.State != "approved" {
		t.Fatalf("overdue approval = %+v", view)
	}
	var state, effective string
	var revision int
	if err := f.st.QueryRow(t.Context(),
		`SELECT state, effective_due_date, revision FROM obligation WHERE reference = 'ob-dec'`).
		Scan(&state, &effective, &revision); err != nil {
		t.Fatalf("read overdue obligation: %v", err)
	}
	if state != filing.ObligationOpen || effective != "2027-02-19" || revision != 3 {
		t.Fatalf("overdue obligation after extension = %s due %s rev %d", state, effective, revision)
	}
	before := f2gSnapshot(t, f.st)
	daily := filing.NewDaily(f.st, f.pack, f.clock)
	if err := daily.RunOverdue(t.Context()); err != nil {
		t.Fatalf("RunOverdue after extension: %v", err)
	}
	f2gAssertUnchanged(t, f.st, before)
	if got := countF2gEvents(t, f, filing.ActionObligationOverdue); got != 0 {
		t.Fatalf("overdue events = %d, want 0", got)
	}
}

func TestF2gDecisionRefusalsValidationAndSendBack(t *testing.T) {
	t.Parallel()
	f := newF2gFixture(t)
	f.seedObligation(f2fOpenObligation())
	created := f.propose()
	before := f2gSnapshot(t, f.st)
	ref := created.Reference
	cases := []struct {
		name   string
		actor  auth.Principal
		body   string
		status int
		ptr    string
		reason string
	}{
		{"missing decision", f1eCheckerA(), `{}`, 422, "/decision", "required"},
		{"unknown decision", f1eCheckerA(), `{"decision":"maybe"}`, 422, "/decision", "unknown_code"},
		{"reject without reason", f1eCheckerA(), `{"decision":"reject"}`, 422, "/reason", "reason_required"},
		{"reject blank reason", f1eCheckerA(), `{"decision":"reject","reason":"  "}`, 422, "/reason", "reason_required"},
		{"long reason", f1eCheckerA(), `{"decision":"approve","reason":"` + strings.Repeat("x", 501) + `"}`, 422, "/reason", "too_long"},
		{"stale revision", f1eCheckerA(), `{"decision":"approve","revision":2}`, 409, "/revision", string(domain.ReasonStaleRevision)},
		{"zero revision", f1eCheckerA(), `{"decision":"approve","revision":0}`, 422, "/revision", "out_of_range"},
		{"maker lacks checker role", f2gMakerA(), `{"decision":"approve"}`, 403, "/roles", string(domain.ReasonRoleMissing)},
		{"checker other office", f2gCheckerB(), `{"decision":"approve"}`, 403, "/office", string(domain.ReasonOfficeScope)},
		{"taxpayer", f1eOwner1(), `{"decision":"approve"}`, 403, "/roles", string(domain.ReasonRoleMissing)},
		{"malformed body", f1eCheckerA(), `{`, 400, "", ""},
	}
	for _, tc := range cases {
		rec := f.decide(tc.actor, ref, tc.body)
		decodeF2fProblem(t, rec, tc.status, tc.ptr, tc.reason)
		f2gAssertUnchanged(t, f.st, before)
	}
	decodeF2fProblem(t, f.decide(f1eCheckerA(), "request-missing", `{"decision":"approve"}`),
		http.StatusNotFound, "", "")
	decodeF2fProblem(t, f.decide(auth.Principal{}, ref, `{"decision":"approve"}`),
		http.StatusUnauthorized, "", "")
	rec := f2fCall(t, f.handler, f1eCheckerA(), http.MethodGet,
		"/api/v1/filing-requests/"+ref+"/decision", "")
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("decision wrong method = %d allow %q", rec.Code, rec.Header().Get("Allow"))
	}
	f2gAssertUnchanged(t, f.st, before)

	sentBack := decodeF2fView(t, f.decide(f1eCheckerA(), ref, `{"decision":"send_back"}`),
		http.StatusOK)
	if sentBack.State != "sent_back" || sentBack.Revision != 2 {
		t.Fatalf("sent back request = %+v", sentBack)
	}
	assertF2fObligationDueUnchanged(t, f.st)
	if got := countF2gEvents(t, f, filing.ActionFilingExtensionDecision); got != 1 {
		t.Fatalf("send back decision events = %d, want 1", got)
	}
}

func TestF2gRejectAndSecondDecisionConflict(t *testing.T) {
	t.Parallel()
	f := newF2gFixture(t)
	f.seedObligation(f2fOpenObligation())
	created := f.propose()
	rec := f.decide(f1eCheckerA(), created.Reference,
		`{"decision":"reject","reason":"No supporting invoices"}`)
	view := decodeF2fView(t, rec, http.StatusOK)
	if view.State != "rejected" || view.Revision != 2 || len(view.History) != 2 {
		t.Fatalf("rejected request = %+v", view)
	}
	assertF2fHistoryRow(t, view.History[1], 2, "proposed", "rejected", "rejected", "principal-checker-a")
	assertF2fObligationDueUnchanged(t, f.st)
	if got := countF2gEvents(t, f, filing.ActionObligationDueDateChanged); got != 0 {
		t.Fatalf("due date events after rejection = %d, want 0", got)
	}
	if got := countF2gEvents(t, f, filing.ActionFilingExtensionDecision); got != 1 {
		t.Fatalf("decision events after rejection = %d, want 1", got)
	}
	before := f2gSnapshot(t, f.st)
	again := f.decide(f2gCheckerA2(), created.Reference,
		`{"decision":"approve"}`)
	decodeF2fProblem(t, again, http.StatusConflict, "/request",
		string(domain.ReasonInvalidState))
	f2gAssertUnchanged(t, f.st, before)
}

func TestF2gPinnedChainSurvivesPackChangeAndVotesRecordLevels(t *testing.T) {
	t.Parallel()
	f := newF2gFixture(t)
	f.seedObligation(f2fOpenObligation())
	created := f.propose()
	f.pack.Filing.Approvals["extension"].Chain[0].Role = "supervisor"
	rec := f.decide(f1eCheckerA(), created.Reference, `{"decision":"approve"}`)
	view := decodeF2fView(t, rec, http.StatusOK)
	if view.State != "approved" {
		t.Fatalf("pinned approval = %+v", view)
	}
}

func TestF2gDecisionStorageIsAppendOnlyAndUnique(t *testing.T) {
	t.Parallel()
	f := newF2gFixture(t)
	f.seedObligation(f2fOpenObligation())
	ref := f.seedRequestAs("request-storage", "principal-owner")
	if _, err := f.st.Exec(t.Context(),
		`INSERT INTO request_vote (request, level, voter, decision, reason, recorded_at)
		 VALUES ($1, 1, 'principal-checker-a', 'approve', '', now())`, ref); err != nil {
		t.Fatalf("seed vote: %v", err)
	}
	if _, err := f.st.Exec(t.Context(),
		`UPDATE request_vote SET decision = 'reject' WHERE request = $1`, ref); err == nil {
		t.Fatal("updating request_vote succeeded, want append-only refusal")
	}
	if _, err := f.st.Exec(t.Context(),
		`DELETE FROM request_vote WHERE request = $1`, ref); err == nil {
		t.Fatal("deleting request_vote succeeded, want append-only refusal")
	}
	if _, err := f.st.Exec(t.Context(),
		`INSERT INTO obligation_extension
		 (request, obligation, previous_due_date, new_due_date, recorded_at)
		 VALUES ($1, 'ob-dec', '2027-01-20', '2027-02-19', now())`, ref); err != nil {
		t.Fatalf("seed extension: %v", err)
	}
	if _, err := f.st.Exec(t.Context(),
		`DELETE FROM obligation_extension WHERE request = $1`, ref); err == nil {
		t.Fatal("deleting obligation_extension succeeded, want append-only refusal")
	}
	if _, err := f.st.Exec(t.Context(),
		`INSERT INTO request_contributor (request, principal) VALUES ($1, 'principal-maker-a')`, ref); err != nil {
		t.Fatalf("seed contributor: %v", err)
	}
	if _, err := f.st.Exec(t.Context(),
		`DELETE FROM request_contributor WHERE request = $1`, ref); err == nil {
		t.Fatal("deleting request_contributor succeeded, want append-only refusal")
	}
}

func TestF2gTwoCheckersDecidingAtOnceApplyOnce(t *testing.T) {
	t.Parallel()
	f := newF2gFixture(t)
	f.seedObligation(f2fOpenObligation())
	created := f.propose()
	actors := []auth.Principal{f1eCheckerA(), f2gCheckerA2()}
	bodies := []string{`{"decision":"approve"}`, `{"decision":"reject","reason":"No"}`}
	results := make([]*httptest.ResponseRecorder, len(actors))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range actors {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			<-start
			results[index] = f2fCall(t, f.handler, actors[index], http.MethodPost,
				"/api/v1/filing-requests/"+created.Reference+"/decision", bodies[index])
		}(i)
	}
	close(start)
	wg.Wait()
	assertF2gRaceResult(t, f, created.Reference, results)
}

func assertF2gRaceResult(t *testing.T, f *f2gFixture, ref string,
	results []*httptest.ResponseRecorder,
) {
	t.Helper()
	succeeded, conflicted := 0, 0
	for _, rec := range results {
		switch rec.Code {
		case http.StatusOK:
			succeeded++
		case http.StatusConflict:
			var problem api.Problem
			if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil ||
				len(problem.Errors) == 0 || problem.Errors[0].Reason != string(domain.ReasonInvalidState) {
				t.Fatalf("race conflict problem = %s", rec.Body.String())
			}
			conflicted++
		default:
			t.Fatalf("race decision status = %d body=%s", rec.Code, rec.Body.String())
		}
	}
	if succeeded != 1 || conflicted != 1 {
		t.Fatalf("race results = %d succeeded, %d conflicted, want one each", succeeded, conflicted)
	}
	if got := f2gRowCount(t, f, `SELECT count(*) FROM request_vote WHERE request = $1`, ref); got != 1 {
		t.Fatalf("race votes = %d, want 1", got)
	}
	state := f2gScalar(t, f, `SELECT state FROM request WHERE reference = $1`, ref)
	extensions := f2gRowCount(t, f, `SELECT count(*) FROM obligation_extension WHERE request = $1`, ref)
	if state == "approved" && extensions != 1 {
		t.Fatalf("approved race extension rows = %d, want 1", extensions)
	}
	if state == "rejected" && extensions != 0 {
		t.Fatalf("rejected race extension rows = %d, want 0", extensions)
	}
}

func f2gRowCount(t *testing.T, f *f2gFixture, query string, args ...any) int {
	t.Helper()
	var count int
	if err := f.st.QueryRow(t.Context(), query, args...).Scan(&count); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return count
}

func f2gScalar(t *testing.T, f *f2gFixture, query string, args ...any) string {
	t.Helper()
	var value string
	if err := f.st.QueryRow(t.Context(), query, args...).Scan(&value); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return value
}

func TestF2gMultiLevelChainRecordsIntermediateVote(t *testing.T) {
	t.Parallel()
	f := newF2gFixture(t)
	f.seedObligation(f2fOpenObligation())
	schedule := f.pack.Filing.Approvals["extension"]
	schedule.Chain = append(schedule.Chain, approval.Level{Role: "supervisor", Minimum: 1})
	f.pack.Filing.Approvals["extension"] = schedule
	created := f.propose()
	if _, err := f.st.Exec(t.Context(),
		`INSERT INTO request_contributor (request, principal) VALUES ($1, 'principal-maker-a')`,
		created.Reference); err != nil {
		t.Fatalf("seed contributor: %v", err)
	}
	first := decodeF2fView(t, f.decide(f1eCheckerA(), created.Reference,
		`{"decision":"approve"}`), http.StatusOK)
	if first.State != "proposed" || first.Revision != 2 || len(first.History) != 2 {
		t.Fatalf("intermediate decision = %+v", first)
	}
	assertF2fHistoryRow(t, first.History[1], 2, "proposed", "proposed", "voted", "principal-checker-a")
	if got := countF2gEvents(t, f, filing.ActionObligationDueDateChanged); got != 0 {
		t.Fatalf("due date events after intermediate vote = %d, want 0", got)
	}
	before := f2gSnapshot(t, f.st)
	decodeF2fProblem(t, f.decide(f1eCheckerA(), created.Reference,
		`{"decision":"approve"}`), http.StatusForbidden, "/roles",
		string(domain.ReasonRoleMissing))
	f2gAssertUnchanged(t, f.st, before)
	final := decodeF2fView(t, f.decide(f2gSupervisorA(), created.Reference,
		`{"decision":"approve"}`), http.StatusOK)
	if final.State != "approved" || final.Revision != 3 || len(final.History) != 3 {
		t.Fatalf("final decision = %+v", final)
	}
	if got := f2gRowCount(t, f, `SELECT count(*) FROM request_vote WHERE request = $1`, created.Reference); got != 2 {
		t.Fatalf("multi-level votes = %d, want 2", got)
	}
	assertF2fObligationDueChanged(t, f)
}

func assertF2fObligationDueChanged(t *testing.T, f *f2gFixture) {
	t.Helper()
	var effective, extended string
	if err := f.st.QueryRow(t.Context(),
		`SELECT effective_due_date, extended_due_date FROM obligation WHERE reference = 'ob-dec'`).
		Scan(&effective, &extended); err != nil {
		t.Fatalf("read extended obligation: %v", err)
	}
	if effective != "2027-02-19" || extended != "2027-02-19" {
		t.Fatalf("obligation due = %s extended %s, want 2027-02-19", effective, extended)
	}
}

func TestF2gEmptyPinnedScheduleFallsBackToPackChain(t *testing.T) {
	t.Parallel()
	f := newF2gFixture(t)
	f.seedObligation(f2fOpenObligation())
	ref := f.seedRequestAs("request-unscheduled", "principal-owner")
	if _, err := f.st.Exec(t.Context(),
		`UPDATE request SET schedule = '{}'::jsonb WHERE reference = $1`, ref); err != nil {
		t.Fatalf("clear schedule: %v", err)
	}
	view := decodeF2fView(t, f.decide(f1eCheckerA(), ref, `{"decision":"approve"}`),
		http.StatusOK)
	if view.State != "approved" {
		t.Fatalf("fallback approval = %+v", view)
	}
	assertF2fObligationDueChanged(t, f)
}

func TestF2gMissingObligationAndUnsupportedKindFailCleanly(t *testing.T) {
	t.Parallel()
	f := newF2gFixture(t)
	f.seedObligation(f2fOpenObligation())
	ref := f.seedRequestAs("request-other-kind", "principal-owner")
	if _, err := f.st.Exec(t.Context(),
		`UPDATE request SET kind = 'unsupported_kind' WHERE reference = $1`, ref); err != nil {
		t.Fatalf("set request kind: %v", err)
	}
	before := f2gSnapshot(t, f.st)
	rec := f.decide(f1eCheckerA(), ref, `{"decision":"approve"}`)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("unsupported kind status = %d body=%s, want 500", rec.Code, rec.Body.String())
	}
	f2gAssertUnchanged(t, f.st, before)
}

func TestF2gDecisionStorageFailuresRollBack(t *testing.T) {
	t.Parallel()
	t.Run("invalid pinned schedule", func(t *testing.T) {
		t.Parallel()
		f := newF2gFixture(t)
		f.seedObligation(f2fOpenObligation())
		created := f.propose()
		if _, err := f.st.Exec(t.Context(),
			`UPDATE request SET schedule =
			   '{"chain":[{"role":"unknown","minimum":1}]}'::jsonb WHERE reference = $1`,
			created.Reference); err != nil {
			t.Fatalf("set invalid schedule: %v", err)
		}
		assertF2gInternalFailure(t, f, created.Reference)
	})
	t.Run("existing extension row", func(t *testing.T) {
		t.Parallel()
		f := newF2gFixture(t)
		f.seedObligation(f2fOpenObligation())
		created := f.propose()
		if _, err := f.st.Exec(t.Context(),
			`INSERT INTO obligation_extension
			 (request, obligation, previous_due_date, new_due_date)
			 VALUES ($1, 'ob-dec', '2027-01-20', '2027-02-19')`,
			created.Reference); err != nil {
			t.Fatalf("seed extension: %v", err)
		}
		assertF2gInternalFailure(t, f, created.Reference)
	})
	t.Run("outbox decision event collision", func(t *testing.T) {
		t.Parallel()
		f := newF2gFixture(t)
		f.seedObligation(f2fOpenObligation())
		created := f.propose()
		if _, err := f.st.Exec(t.Context(),
			`INSERT INTO outbox
			 (event_id, specversion, event_type, source, subject, revision, sequence,
			  event_time, data, envelope)
			 VALUES ($1, '1.0', 'io.civiclevy.filing.seed', $2, 'typereg-a', 1, 50,
			         now(), '{}'::jsonb, '{}'::jsonb)`,
			"filing-extension-decision:"+created.Reference+":2", filing.Source); err != nil {
			t.Fatalf("seed outbox collision: %v", err)
		}
		assertF2gInternalFailure(t, f, created.Reference)
	})
	t.Run("malformed stored payload", func(t *testing.T) {
		t.Parallel()
		f := newF2gFixture(t)
		f.seedObligation(f2fOpenObligation())
		created := f.propose()
		if _, err := f.st.Exec(t.Context(),
			`UPDATE request SET payload = '{"requested_days":"bad"}'::jsonb WHERE reference = $1`,
			created.Reference); err != nil {
			t.Fatalf("set malformed payload: %v", err)
		}
		assertF2gInternalFailure(t, f, created.Reference)
	})
	t.Run("invalid stored vote", func(t *testing.T) {
		t.Parallel()
		f := newF2gFixture(t)
		f.seedObligation(f2fOpenObligation())
		created := f.propose()
		if _, err := f.st.Exec(t.Context(),
			`INSERT INTO request_vote (request, level, voter, decision, reason)
			 VALUES ($1, 1, 'principal-maker-a', 'reject', 'stale')`,
			created.Reference); err != nil {
			t.Fatalf("seed invalid vote: %v", err)
		}
		assertF2gInternalFailure(t, f, created.Reference)
	})
	t.Run("missing pack approval chain", func(t *testing.T) {
		t.Parallel()
		f := newF2gFixture(t)
		f.seedObligation(f2fOpenObligation())
		delete(f.pack.Filing.Approvals, "extension")
		before := f2gSnapshot(t, f.st)
		rec := f2fCall(t, f.handler, f1eOwner1(), http.MethodPost,
			"/api/v1/obligations/ob-dec/extension-requests", `{"reason":"Additional time"}`)
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("missing approval chain status = %d body=%s", rec.Code, rec.Body.String())
		}
		f2gAssertUnchanged(t, f.st, before)
	})
}

func assertF2gInternalFailure(t *testing.T, f *f2gFixture, requestRef string) {
	t.Helper()
	before := f2gSnapshot(t, f.st)
	rec := f.decide(f1eCheckerA(), requestRef, `{"decision":"approve"}`)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("decision failure status = %d body=%s", rec.Code, rec.Body.String())
	}
	f2gAssertUnchanged(t, f.st, before)
}
