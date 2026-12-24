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

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

var f2fStart = time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)

type f2fFixture struct {
	t       *testing.T
	handler http.Handler
	st      *store.Store
	clock   *dailyTestClock
	pack    *countrypack.Pack
}

func newF2fFixture(t *testing.T) *f2fFixture {
	t.Helper()
	c := newDailyTestClock(f2fStart)
	pack, err := countrypack.Default(clock.NewFixedClock(f2fStart))
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	st := openFilingTestStore(t)
	return &f2fFixture{
		t: t, handler: filing.NewRequestHandler(st, pack, c),
		st: st, clock: c, pack: pack,
	}
}

func (f *f2fFixture) seedObligation(o f1eObligation) {
	f.t.Helper()
	insertFilingView(f.t, f.st, "typereg-a", "000000001", "principal-owner", "A", "vat")
	insertFilingObligation(f.t, f.st, o)
}

func f2fOpenObligation() f1eObligation {
	return f1eObligation{
		ref: "ob-dec", registration: "typereg-a", periodStart: "2026-12-15",
		opensOn: "2027-01-01", statutory: "2027-01-20", effective: "2027-01-20", state: "open",
	}
}

func f2fCall(t *testing.T, handler http.Handler, actor auth.Principal,
	method, target, body string,
) *httptest.ResponseRecorder {
	t.Helper()
	ctx := t.Context()
	if actor.ID != "" || len(actor.Roles) > 0 {
		ctx = auth.WithPrincipal(ctx, actor)
	}
	req := httptest.NewRequestWithContext(ctx, method, target, strings.NewReader(body))
	if body == "" {
		req.Body = http.NoBody
		req.ContentLength = 0
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func decodeF2fView(t *testing.T, rec *httptest.ResponseRecorder, want int) filing.RequestView {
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

func decodeF2fProblem(t *testing.T, rec *httptest.ResponseRecorder,
	want int, pointer, reason string,
) api.Problem {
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
		return problem
	}
	if len(problem.Errors) == 0 || problem.Errors[0].Pointer != pointer ||
		problem.Errors[0].Reason != reason || problem.Errors[0].Detail == "" {
		t.Fatalf("problem errors = %+v, want %s %s with detail", problem.Errors, pointer, reason)
	}
	return problem
}

func f2fSnapshot(t *testing.T, st *store.Store) string {
	t.Helper()
	var snapshot string
	if err := st.QueryRow(t.Context(),
		`SELECT
		   COALESCE((SELECT string_agg(to_jsonb(r)::text, ',' ORDER BY r.reference)
		             FROM request r), '') ||
		   '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(h)::text, ',' ORDER BY h.request, h.sequence)
		             FROM request_history h), '') ||
		   '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(o)::text, ',' ORDER BY o.reference)
		             FROM obligation o), '')`).Scan(&snapshot); err != nil {
		t.Fatalf("snapshot request state: %v", err)
	}
	return snapshot
}

func assertF2fUnchanged(t *testing.T, st *store.Store, before string) {
	t.Helper()
	if after := f2fSnapshot(t, st); after != before {
		t.Fatalf("refusal changed stored state:\nbefore=%s\nafter=%s", before, after)
	}
}

func f2fSeedRequest(t *testing.T, st *store.Store, reference, kind, state string) {
	t.Helper()
	_, err := st.Exec(t.Context(),
		`INSERT INTO request
		 (reference, kind, subject_kind, subject_reference, subject_revision, state,
		  proposed_by, office, payload, reason, revision)
		 VALUES ($1, $2, 'obligation', 'ob-dec', 1, $3, 'principal-owner', 'A',
		         '{}'::jsonb, 'seeded', 1)`,
		reference, kind, state)
	if err != nil {
		t.Fatalf("seed request %s: %v", reference, err)
	}
}

func TestF2fOwnerRequestsExtensionWithoutMovingDueDate(t *testing.T) {
	t.Parallel()
	f := newF2fFixture(t)
	f.seedObligation(f2fOpenObligation())
	before := f2fSnapshot(t, f.st)
	path := "/api/v1/obligations/ob-dec/extension-requests"

	for _, tc := range []struct {
		name    string
		body    string
		pointer string
		reason  string
	}{
		{"absent reason", `{}`, "/reason", "reason_required"},
		{"blank reason", `{"reason":"   "}`, "/reason", "reason_required"},
		{"long reason", `{"reason":"` + strings.Repeat("x", 501) + `"}`, "/reason", "too_long"},
		{"days above pack", `{"reason":"Need time","requested_days":31}`, "/requested_days", "extension_days_exceed_limit"},
		{"days zero", `{"reason":"Need time","requested_days":0}`, "/requested_days", "extension_days_exceed_limit"},
	} {
		rec := f2fCall(t, f.handler, f1eOwner1(), http.MethodPost, path, tc.body)
		decodeF2fProblem(t, rec, http.StatusUnprocessableEntity, tc.pointer, tc.reason)
		assertF2fUnchanged(t, f.st, before)
	}
	both := f2fCall(t, f.handler, f1eOwner1(), http.MethodPost, path,
		`{"reason":"","requested_days":99}`)
	problem := decodeF2fProblem(t, both, http.StatusUnprocessableEntity, "", "")
	if len(problem.Errors) != 2 {
		t.Fatalf("combined validation errors = %+v, want 2 issues", problem.Errors)
	}
	assertF2fUnchanged(t, f.st, before)

	rec := f2fCall(t, f.handler, f1eOwner1(), http.MethodPost, path,
		`{"reason":"  Additional time to gather invoices  "}`)
	view := decodeF2fView(t, rec, http.StatusCreated)
	if rec.Header().Get("Location") != "/api/v1/filing-requests/"+view.Reference {
		t.Fatalf("Location = %q", rec.Header().Get("Location"))
	}
	assertF2fCreatedView(t, view)
	if len(view.History) != 1 {
		t.Fatalf("history = %+v, want one proposed row", view.History)
	}
	assertF2fHistoryRow(t, view.History[0], 1, "", "proposed", "proposed", "principal-owner")

	read := decodeF2fView(t, f2fCall(t, f.handler, f1eOwner1(), http.MethodGet,
		"/api/v1/filing-requests/"+view.Reference, ""), http.StatusOK)
	if read.Reference != view.Reference || read.State != "proposed" || len(read.History) != 1 {
		t.Fatalf("read request = %+v", read)
	}
	assertF2fObligationDueUnchanged(t, f.st)

	withdrawn := decodeF2fView(t, f2fCall(t, f.handler, f1eOwner1(), http.MethodPost,
		"/api/v1/filing-requests/"+view.Reference+"/withdrawal", ""), http.StatusOK)
	if withdrawn.State != "withdrawn" || withdrawn.Revision != 2 || len(withdrawn.History) != 2 {
		t.Fatalf("withdrawn request = %+v", withdrawn)
	}
	assertF2fHistoryRow(t, withdrawn.History[1], 2, "proposed", "withdrawn", "withdrawn", "principal-owner")
	assertF2fObligationDueUnchanged(t, f.st)

	before = f2fSnapshot(t, f.st)
	again := f2fCall(t, f.handler, f1eOwner1(), http.MethodPost,
		"/api/v1/filing-requests/"+view.Reference+"/withdrawal", `{}`)
	decodeF2fProblem(t, again, http.StatusConflict, "/request", string(domain.ReasonInvalidState))
	assertF2fUnchanged(t, f.st, before)
}

func assertF2fCreatedView(t *testing.T, view filing.RequestView) {
	t.Helper()
	if !strings.HasPrefix(view.Reference, "request-") || view.Kind != "extension" ||
		view.SubjectKind != "obligation" || view.SubjectReference != "ob-dec" ||
		view.SubjectRevision != 1 || view.State != "proposed" ||
		view.ProposedBy != "principal-owner" || view.Office != "A" ||
		view.Reason != "Additional time to gather invoices" ||
		view.RequestedDays != 30 || view.CurrentDueDate != "2027-01-20" ||
		view.ProposedDueDate != "2027-02-19" || view.Revision != 1 {
		t.Fatalf("created request = %+v", view)
	}
}

func assertF2fHistoryRow(t *testing.T, row filing.RequestHistoryEntry,
	sequence int, from, to, cause, actor string,
) {
	t.Helper()
	if row.Sequence != sequence || row.FromState != from || row.ToState != to ||
		row.Cause != cause || row.Actor != actor || !row.RecordedAt.Equal(f2fStart) {
		t.Fatalf("history row = %+v, want %d %s -> %s %s by %s at %s",
			row, sequence, from, to, cause, actor, f2fStart)
	}
}

func assertF2fObligationDueUnchanged(t *testing.T, st *store.Store) {
	t.Helper()
	var due, state string
	if err := st.QueryRow(t.Context(),
		`SELECT effective_due_date, state FROM obligation WHERE reference = 'ob-dec'`).
		Scan(&due, &state); err != nil {
		t.Fatalf("read obligation: %v", err)
	}
	if due != "2027-01-20" || state != "open" {
		t.Fatalf("obligation = due %s state %s, want unchanged open due 2027-01-20", due, state)
	}
}

func TestF2fExtensionShortRequestedLengthShiftsWeekend(t *testing.T) {
	t.Parallel()
	f := newF2fFixture(t)
	f.seedObligation(f2fOpenObligation())
	view := decodeF2fView(t, f2fCall(t, f.handler, f1eOwner1(), http.MethodPost,
		"/api/v1/obligations/ob-dec/extension-requests",
		`{"reason":"Short extension","requested_days":10}`), http.StatusCreated)
	if view.RequestedDays != 10 || view.ProposedDueDate != "2027-02-01" ||
		view.CurrentDueDate != "2027-01-20" {
		t.Fatalf("short extension = %+v, want 10 days proposed 2027-02-01", view)
	}
}

func TestF2fExtensionConflictsAndLimit(t *testing.T) {
	t.Parallel()
	path := "/api/v1/obligations/ob-dec/extension-requests"
	t.Run("pending then limit then filed", func(t *testing.T) {
		t.Parallel()
		f := newF2fFixture(t)
		f.seedObligation(f2fOpenObligation())
		decodeF2fView(t, f2fCall(t, f.handler, f1eOwner1(), http.MethodPost, path,
			`{"reason":"First"}`), http.StatusCreated)
		before := f2fSnapshot(t, f.st)
		second := f2fCall(t, f.handler, f1eOwner1(), http.MethodPost, path,
			`{"reason":"Second"}`)
		decodeF2fProblem(t, second, http.StatusConflict, "/obligation",
			string(domain.ReasonExtensionAlreadyPending))
		assertF2fUnchanged(t, f.st, before)
	})
	t.Run("limit reached", func(t *testing.T) {
		t.Parallel()
		f := newF2fFixture(t)
		f.seedObligation(f2fOpenObligation())
		f2fSeedRequest(t, f.st, "request-approved", "extension", "approved")
		before := f2fSnapshot(t, f.st)
		rec := f2fCall(t, f.handler, f1eOwner1(), http.MethodPost, path,
			`{"reason":"Beyond limit"}`)
		decodeF2fProblem(t, rec, http.StatusConflict, "/obligation",
			string(domain.ReasonExtensionLimitReached))
		assertF2fUnchanged(t, f.st, before)
	})
	t.Run("limit reached by extended due date", func(t *testing.T) {
		t.Parallel()
		f := newF2fFixture(t)
		o := f2fOpenObligation()
		o.effective = "2027-02-19"
		o.extended = "2027-02-19"
		f.seedObligation(o)
		before := f2fSnapshot(t, f.st)
		rec := f2fCall(t, f.handler, f1eOwner1(), http.MethodPost, path,
			`{"reason":"Already extended"}`)
		decodeF2fProblem(t, rec, http.StatusConflict, "/obligation",
			string(domain.ReasonExtensionLimitReached))
		assertF2fUnchanged(t, f.st, before)
	})
	t.Run("already filed", func(t *testing.T) {
		t.Parallel()
		f := newF2fFixture(t)
		o := f2fOpenObligation()
		o.state = "filed"
		o.filedReturn = "return-1"
		f.seedObligation(o)
		before := f2fSnapshot(t, f.st)
		rec := f2fCall(t, f.handler, f1eOwner1(), http.MethodPost, path,
			`{"reason":"Too late to extend"}`)
		decodeF2fProblem(t, rec, http.StatusConflict, "/obligation",
			string(domain.ReasonObligationAlreadyFiled))
		assertF2fUnchanged(t, f.st, before)
	})
	t.Run("other open request", func(t *testing.T) {
		t.Parallel()
		f := newF2fFixture(t)
		f.seedObligation(f2fOpenObligation())
		f2fSeedRequest(t, f.st, "request-sent-back", "extension", "sent_back")
		before := f2fSnapshot(t, f.st)
		rec := f2fCall(t, f.handler, f1eOwner1(), http.MethodPost, path,
			`{"reason":"Another attempt"}`)
		decodeF2fProblem(t, rec, http.StatusConflict, "/obligation",
			string(domain.ReasonRequestAlreadyOpen))
		assertF2fUnchanged(t, f.st, before)
	})
}

func TestF2fExtensionTooLateBoundaryAndAllowAfterDue(t *testing.T) {
	t.Parallel()
	t.Run("boundary and four days late", func(t *testing.T) {
		t.Parallel()
		f := newF2fFixture(t)
		f.seedObligation(f1eObligation{
			ref: "ob-dec", registration: "typereg-a", periodStart: "2027-01-01",
			opensOn: "2027-02-01", statutory: "2027-02-20", effective: "2027-02-22",
			state: "open",
		})
		f.clock.Set(time.Date(2027, 2, 18, 9, 0, 0, 0, time.UTC))
		before := f2fSnapshot(t, f.st)
		late := f2fCall(t, f.handler, f1eOwner1(), http.MethodPost,
			"/api/v1/obligations/ob-dec/extension-requests", `{"reason":"Too late"}`)
		decodeF2fProblem(t, late, http.StatusUnprocessableEntity, "/obligation", "extension_too_late")
		assertF2fUnchanged(t, f.st, before)
		f.clock.Set(time.Date(2027, 2, 17, 9, 0, 0, 0, time.UTC))
		view := decodeF2fView(t, f2fCall(t, f.handler, f1eOwner1(), http.MethodPost,
			"/api/v1/obligations/ob-dec/extension-requests", `{"reason":"Exactly five days"}`),
			http.StatusCreated)
		if view.State != "proposed" || view.CurrentDueDate != "2027-02-22" {
			t.Fatalf("boundary request = %+v", view)
		}
	})
	t.Run("after due refused unless pack allows", func(t *testing.T) {
		t.Parallel()
		f := newF2fFixture(t)
		f.seedObligation(f2fOpenObligation())
		f.clock.Set(time.Date(2027, 1, 21, 9, 0, 0, 0, time.UTC))
		before := f2fSnapshot(t, f.st)
		rec := f2fCall(t, f.handler, f1eOwner1(), http.MethodPost,
			"/api/v1/obligations/ob-dec/extension-requests", `{"reason":"After due"}`)
		decodeF2fProblem(t, rec, http.StatusUnprocessableEntity, "/obligation", "extension_too_late")
		assertF2fUnchanged(t, f.st, before)

		f.pack.Filing.Extensions.AllowAfterDue = true
		view := decodeF2fView(t, f2fCall(t, f.handler, f1eOwner1(), http.MethodPost,
			"/api/v1/obligations/ob-dec/extension-requests", `{"reason":"After due allowed"}`),
			http.StatusCreated)
		if view.State != "proposed" {
			t.Fatalf("after due request = %+v", view)
		}
	})
}

func TestF2fVisibilityRolesMethodsAndBadBodies(t *testing.T) {
	t.Parallel()
	f := newF2fFixture(t)
	f.seedObligation(f2fOpenObligation())
	path := "/api/v1/obligations/ob-dec/extension-requests"
	before := f2fSnapshot(t, f.st)

	legal := auth.Principal{
		ID: "principal-legal", Roles: []auth.Role{auth.RoleLegalOfficer},
		Office: "A", Offices: []auth.Office{"A"},
	}
	checker := f1eCheckerA()
	for _, tc := range []struct {
		name   string
		actor  auth.Principal
		method string
		target string
		status int
		ptr    string
		reason string
	}{
		{"other applicant create", f1eOwner2(), http.MethodPost, path, http.StatusNotFound, "", ""},
		{"legal officer create", legal, http.MethodPost, path, http.StatusForbidden, "/roles", string(domain.ReasonRoleMissing)},
		{"checker create", checker, http.MethodPost, path, http.StatusForbidden, "/roles", string(domain.ReasonRoleMissing)},
		{"unknown obligation", f1eOwner1(), http.MethodPost, "/api/v1/obligations/ob-missing/extension-requests", http.StatusNotFound, "", ""},
		{"malformed body", f1eOwner1(), http.MethodPost, path, http.StatusBadRequest, "", ""},
	} {
		body := `{"reason":"Need more time"}`
		if tc.name == "malformed body" {
			body = "{"
		}
		rec := f2fCall(t, f.handler, tc.actor, tc.method, tc.target, body)
		decodeF2fProblem(t, rec, tc.status, tc.ptr, tc.reason)
		assertF2fUnchanged(t, f.st, before)
	}

	rec := f2fCall(t, f.handler, auth.Principal{}, http.MethodPost, path, `{"reason":"Need more time"}`)
	decodeF2fProblem(t, rec, http.StatusUnauthorized, "", "")
	rec = f2fCall(t, f.handler, f1eOwner1(), http.MethodGet, path, "")
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("wrong method status = %d allow=%q", rec.Code, rec.Header().Get("Allow"))
	}
	assertF2fUnchanged(t, f.st, before)

	if _, err := f.st.Exec(t.Context(),
		`UPDATE registration_view SET view_state = $2 WHERE registration_reference = $1`,
		"typereg-a", filing.ViewStale); err != nil {
		t.Fatalf("mark view stale: %v", err)
	}
	before = f2fSnapshot(t, f.st)
	stale := f2fCall(t, f.handler, f1eOwner1(), http.MethodPost, path,
		`{"reason":"Need more time"}`)
	decodeF2fProblem(t, stale, http.StatusConflict, "/registration_reference",
		string(domain.ReasonRegistrationViewNotReady))
	assertF2fUnchanged(t, f.st, before)
	if _, err := f.st.Exec(t.Context(),
		`UPDATE registration_view SET view_state = $2 WHERE registration_reference = $1`,
		"typereg-a", filing.ViewReady); err != nil {
		t.Fatalf("mark view ready: %v", err)
	}

	created := decodeF2fView(t, f2fCall(t, f.handler, f1eOwner1(), http.MethodPost, path,
		`{"reason":"Need more time"}`), http.StatusCreated)
	requestPath := "/api/v1/filing-requests/" + created.Reference
	before = f2fSnapshot(t, f.st)
	for _, tc := range []struct {
		name   string
		actor  auth.Principal
		method string
		target string
		body   string
		status int
		ptr    string
		reason string
	}{
		{"other applicant read", f1eOwner2(), http.MethodGet, requestPath, "", http.StatusNotFound, "", ""},
		{"legal officer read", legal, http.MethodGet, requestPath, "", http.StatusForbidden, "/roles", string(domain.ReasonRoleMissing)},
		{"unknown read", f1eOwner1(), http.MethodGet, "/api/v1/filing-requests/request-missing", "", http.StatusNotFound, "", ""},
		{"other applicant withdraw", f1eOwner2(), http.MethodPost, requestPath + "/withdrawal", "", http.StatusNotFound, "", ""},
		{"checker withdraw", checker, http.MethodPost, requestPath + "/withdrawal", "", http.StatusForbidden, "/roles", string(domain.ReasonRoleMissing)},
		{"stale withdrawal revision", f1eOwner1(), http.MethodPost, requestPath + "/withdrawal", `{"revision":2}`, http.StatusConflict, "/revision", string(domain.ReasonStaleRevision)},
		{"withdrawal long reason", f1eOwner1(), http.MethodPost, requestPath + "/withdrawal", `{"reason":"` + strings.Repeat("y", 501) + `"}`, http.StatusUnprocessableEntity, "/reason", "too_long"},
		{"withdrawal malformed body", f1eOwner1(), http.MethodPost, requestPath + "/withdrawal", "{", http.StatusBadRequest, "", ""},
	} {
		rec := f2fCall(t, f.handler, tc.actor, tc.method, tc.target, tc.body)
		decodeF2fProblem(t, rec, tc.status, tc.ptr, tc.reason)
		assertF2fUnchanged(t, f.st, before)
	}
	rec = f2fCall(t, f.handler, f1eOwner1(), http.MethodPost, requestPath, "")
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != http.MethodGet {
		t.Fatalf("request read wrong method status = %d allow=%q", rec.Code, rec.Header().Get("Allow"))
	}
	rec = f2fCall(t, f.handler, f1eOwner1(), http.MethodGet, requestPath+"/withdrawal", "")
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("withdrawal wrong method status = %d allow=%q", rec.Code, rec.Header().Get("Allow"))
	}
	decodeF2fProblem(t, f2fCall(t, f.handler, f1eOwner1(), http.MethodGet,
		"/api/v1/filing-requests/other/unknown/path", ""), http.StatusNotFound, "", "")
}

func TestF2fRequestStorageRulesAndAppendOnlyHistory(t *testing.T) {
	t.Parallel()
	f := newF2fFixture(t)
	f.seedObligation(f2fOpenObligation())
	created := decodeF2fView(t, f2fCall(t, f.handler, f1eOwner1(), http.MethodPost,
		"/api/v1/obligations/ob-dec/extension-requests", `{"reason":"Need more time"}`),
		http.StatusCreated)

	_, err := f.st.Exec(t.Context(),
		`INSERT INTO request
		 (reference, kind, subject_kind, subject_reference, subject_revision, state,
		  proposed_by, office, payload, reason, revision)
		 VALUES ('request-direct-second', 'extension', 'obligation', 'ob-dec', 1,
		         'proposed', 'principal-other', 'A', '{}'::jsonb, 'duplicate', 1)`)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
		t.Fatalf("direct second open request error = %v, want unique violation 23505", err)
	}
	if _, err := f.st.Exec(t.Context(),
		`UPDATE request_history SET cause = 'changed' WHERE request = $1`, created.Reference); err == nil {
		t.Fatal("updating request history succeeded, want append-only refusal")
	}
	if _, err := f.st.Exec(t.Context(),
		`DELETE FROM request_history WHERE request = $1`, created.Reference); err == nil {
		t.Fatal("deleting request history succeeded, want append-only refusal")
	}
}
