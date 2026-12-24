package filing_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func f5eMakerB() auth.Principal {
	return auth.Principal{
		ID: "principal-maker-b", Roles: []auth.Role{auth.RoleMaker},
		Office: "B", Offices: []auth.Office{"B"}, Segments: []string{"small"},
	}
}

func f5eMakerOtherSegment() auth.Principal {
	return auth.Principal{
		ID: "principal-maker-micro", Roles: []auth.Role{auth.RoleMaker},
		Office: "A", Offices: []auth.Office{"A"}, Segments: []string{"micro"},
	}
}

func f5eCancellationPath(returnRef string) string {
	return "/api/v1/returns/" + returnRef + "/cancellation-requests"
}

func f5eSeedReturn(t *testing.T, st *store.Store, kind, state string, standing int) {
	t.Helper()
	insertFilingView(t, st, "typereg-a", "000000001", "principal-owner", "A", "vat")
	insertFilingObligation(t, st, f1eObligation{
		ref: "ob-dec", registration: "typereg-a", periodStart: "2026-12-15",
		opensOn: "2027-01-01", statutory: "2027-01-20", effective: "2027-01-20",
		state: "filed", filedReturn: "return-1", revision: 2,
	})
	if _, err := st.Exec(t.Context(),
		`INSERT INTO tax_return
		 (reference, obligation, registration_reference, return_type,
		  standing_version, latest_version_no, revision)
		 VALUES ('return-1', 'ob-dec', 'typereg-a', 'vat_monthly', $1, 1, 2)`,
		standing); err != nil {
		t.Fatalf("seed tax return: %v", err)
	}
	if kind == "" {
		return
	}
	f5eInsertVersion(t, st, 1, kind, state, 4)
}

func f5eInsertVersion(t *testing.T, st *store.Store, version int,
	kind, state string, revision int,
) {
	t.Helper()
	if _, err := st.Exec(t.Context(),
		`INSERT INTO return_version
		 ("return", version_no, kind, prior_version, state, channel, definition_code,
		  definition_version, content, content_digest, nil, reason,
		  acknowledged_warnings, submitted_by, on_behalf_of, filed_at, filed_on, revision)
		 VALUES ('return-1', $1, $2, 0, $3, 'api', 'vat_monthly', 1,
		         '{"fields":{},"nil":false}'::jsonb, $4, false, '', '[]'::jsonb,
		         'principal-owner', '', '2027-01-05T09:00:00Z', '2027-01-05', $5)`,
		version, kind, state, strings.Repeat("a", 64), revision); err != nil {
		t.Fatalf("seed return version %d: %v", version, err)
	}
}

func f5eSubjectSnapshot(t *testing.T, st *store.Store) string {
	t.Helper()
	var snapshot string
	if err := st.QueryRow(t.Context(),
		`SELECT
		   COALESCE((SELECT string_agg(to_jsonb(rv)::text, ',' ORDER BY rv.registration_reference)
		             FROM registration_view rv), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(o)::text, ',' ORDER BY o.reference)
		             FROM obligation o), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(oh)::text, ',' ORDER BY oh.id)
		             FROM obligation_history oh), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(tr)::text, ',' ORDER BY tr.reference)
		             FROM tax_return tr), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(v)::text, ',' ORDER BY v."return", v.version_no)
		             FROM return_version v), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(vh)::text, ',' ORDER BY vh.id)
		             FROM return_version_history vh), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(ob)::text, ',' ORDER BY ob.event_id)
		             FROM outbox ob), '')`).Scan(&snapshot); err != nil {
		t.Fatalf("read F5e subject snapshot: %v", err)
	}
	return snapshot
}

func f5eSnapshot(t *testing.T, st *store.Store) string {
	t.Helper()
	var snapshot string
	if err := st.QueryRow(t.Context(),
		`SELECT
		   COALESCE((SELECT string_agg(to_jsonb(r)::text, ',' ORDER BY r.reference)
		             FROM request r), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(h)::text, ',' ORDER BY h.request, h.sequence)
		             FROM request_history h), '')`).Scan(&snapshot); err != nil {
		t.Fatalf("read F5e request snapshot: %v", err)
	}
	return snapshot
}

func f5eAssertUnchanged(t *testing.T, st *store.Store, before string) {
	t.Helper()
	if after := f5eSnapshot(t, st); after != before {
		t.Fatalf("refusal changed request state:\nbefore=%s\nafter=%s", before, after)
	}
}

func f5ePost(t *testing.T, f *f2fFixture, actor auth.Principal,
	returnRef, body string,
) *httptest.ResponseRecorder {
	t.Helper()
	return f2fCall(t, f.handler, actor, http.MethodPost,
		f5eCancellationPath(returnRef), body)
}

func TestF5eMakerAsksToCancelPostedTaxpayerVersion(t *testing.T) {
	t.Parallel()
	f := newF2fFixture(t)
	f5eSeedReturn(t, f.st, "original", "posted", 1)
	subjectBefore := f5eSubjectSnapshot(t, f.st)

	rec := f5ePost(t, f, f2gMakerA(), "return-1",
		`{"reason":"  Filed for the wrong period  "}`)
	created := decodeF2fView(t, rec, http.StatusCreated)
	if !strings.HasPrefix(created.Reference, "request-") ||
		created.Kind != filing.RequestKindCancellation ||
		created.SubjectKind != filing.RequestSubjectReturn ||
		created.SubjectReference != "return-1" || created.SubjectRevision != 2 ||
		created.State != filing.RequestStateProposed ||
		created.ProposedBy != "principal-maker-a" || created.Office != "A" ||
		created.Reason != "Filed for the wrong period" || created.Revision != 1 ||
		len(created.History) != 1 {
		t.Fatalf("created cancellation request = %+v", created)
	}
	if got := rec.Header().Get("Location"); got != "/api/v1/filing-requests/"+created.Reference {
		t.Fatalf("Location = %q, want filing request location", got)
	}
	assertF2fHistoryRow(t, created.History[0], 1, "", "proposed", "proposed", "principal-maker-a")
	if got := f5eSubjectSnapshot(t, f.st); got != subjectBefore {
		t.Fatalf("proposing cancellation changed the return or obligation:\nbefore=%s\nafter=%s",
			subjectBefore, got)
	}
	var count, history int
	if err := f.st.QueryRow(t.Context(),
		`SELECT (SELECT count(*) FROM request WHERE reference = $1),
		        (SELECT count(*) FROM request_history WHERE request = $1)`,
		created.Reference).Scan(&count, &history); err != nil {
		t.Fatalf("read stored cancellation request: %v", err)
	}
	if count != 1 || history != 1 {
		t.Fatalf("stored cancellation rows = request %d history %d, want 1/1", count, history)
	}
	var schedule, payload string
	if err := f.st.QueryRow(t.Context(),
		`SELECT schedule::text, payload::text FROM request WHERE reference = $1`,
		created.Reference).Scan(&schedule, &payload); err != nil {
		t.Fatalf("read cancellation payload: %v", err)
	}
	if !strings.Contains(schedule, `"checker"`) {
		t.Fatalf("cancellation schedule = %s, want checker chain", schedule)
	}
	var pinned filing.CancellationPayload
	if err := json.Unmarshal([]byte(payload), &pinned); err != nil {
		t.Fatalf("decode cancellation payload: %v; payload=%s", err, payload)
	}
	if pinned.Version != 1 || pinned.VersionRevision != 4 {
		t.Fatalf("cancellation payload = %+v, want version 1 revision 4", pinned)
	}
}

func TestF5eCancellationRequestRefusesBadInputAndAuthorization(t *testing.T) {
	t.Parallel()
	f := newF2fFixture(t)
	f5eSeedReturn(t, f.st, "original", "posted", 1)
	before := f5eSnapshot(t, f.st)
	for _, tc := range []struct {
		name    string
		actor   auth.Principal
		target  string
		body    string
		status  int
		pointer string
		reason  string
	}{
		{"applicant", f1eOwner1(), f5eCancellationPath("return-1"),
			`{"reason":"Cancel it"}`, http.StatusForbidden, "/roles", string(domain.ReasonRoleMissing)},
		{"checker", f1eCheckerA(), f5eCancellationPath("return-1"),
			`{"reason":"Cancel it"}`, http.StatusForbidden, "/roles", string(domain.ReasonRoleMissing)},
		{"other office", f5eMakerB(), f5eCancellationPath("return-1"),
			`{"reason":"Cancel it"}`, http.StatusForbidden, "/office", string(domain.ReasonOfficeScope)},
		{"other segment", f5eMakerOtherSegment(), f5eCancellationPath("return-1"),
			`{"reason":"Cancel it"}`, http.StatusForbidden, "/office", string(domain.ReasonOfficeScope)},
		{"absent reason", f2gMakerA(), f5eCancellationPath("return-1"),
			`{}`, http.StatusUnprocessableEntity, "/reason", "reason_required"},
		{"blank reason", f2gMakerA(), f5eCancellationPath("return-1"),
			`{"reason":"   "}`, http.StatusUnprocessableEntity, "/reason", "reason_required"},
		{"long reason", f2gMakerA(), f5eCancellationPath("return-1"),
			`{"reason":"` + strings.Repeat("x", 501) + `"}`,
			http.StatusUnprocessableEntity, "/reason", "too_long"},
		{"unknown return", f2gMakerA(), f5eCancellationPath("return-missing"),
			`{"reason":"Cancel it"}`, http.StatusNotFound, "", ""},
		{"malformed body", f2gMakerA(), f5eCancellationPath("return-1"),
			`{`, http.StatusBadRequest, "", ""},
	} {
		rec := f2fCall(t, f.handler, tc.actor, http.MethodPost, tc.target, tc.body)
		decodeF2fProblem(t, rec, tc.status, tc.pointer, tc.reason)
		f5eAssertUnchanged(t, f.st, before)
	}
	rec := f5ePost(t, f, auth.Principal{}, "return-1", `{"reason":"Cancel it"}`)
	decodeF2fProblem(t, rec, http.StatusUnauthorized, "", "")
	f5eAssertUnchanged(t, f.st, before)
	rec = f2fCall(t, f.handler, f2gMakerA(), http.MethodGet,
		f5eCancellationPath("return-1"), "")
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("wrong method status = %d allow=%q", rec.Code, rec.Header().Get("Allow"))
	}
	f5eAssertUnchanged(t, f.st, before)
}

func TestF5eCancellationRequestRefusesStaleRegistrationView(t *testing.T) {
	t.Parallel()
	f := newF2fFixture(t)
	f5eSeedReturn(t, f.st, "original", "posted", 1)
	if _, err := f.st.Exec(t.Context(),
		`UPDATE registration_view SET view_state = $2 WHERE registration_reference = $1`,
		"typereg-a", filing.ViewStale); err != nil {
		t.Fatalf("mark view stale: %v", err)
	}
	before := f5eSnapshot(t, f.st)
	rec := f5ePost(t, f, f2gMakerA(), "return-1", `{"reason":"Cancel it"}`)
	decodeF2fProblem(t, rec, http.StatusConflict, "/registration_reference",
		string(domain.ReasonRegistrationViewNotReady))
	f5eAssertUnchanged(t, f.st, before)
}

func TestF5eAuthorityInitiatedVersionCannotBeCancelled(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		kind  string
		state string
	}{
		{"deemed posted", "deemed", "posted"},
		{"deemed handed over", "deemed", "handed_over"},
		{"officer revision", "officer_revision", "posted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newF2fFixture(t)
			f5eSeedReturn(t, f.st, tc.kind, tc.state, 1)
			before := f5eSnapshot(t, f.st)
			rec := f5ePost(t, f, f2gMakerA(), "return-1", `{"reason":"Cancel it"}`)
			decodeF2fProblem(t, rec, http.StatusConflict, "/version",
				string(domain.ReasonAuthorityInitiatedNotCancellable))
			f5eAssertUnchanged(t, f.st, before)
		})
	}
}

func TestF5eVersionInFlightCannotBeCancelled(t *testing.T) {
	t.Parallel()
	for _, state := range []string{
		"submitted", "awaiting_prior", "awaiting_approval", "assessed", "handed_over",
	} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			f := newF2fFixture(t)
			f5eSeedReturn(t, f.st, "original", state, 1)
			before := f5eSnapshot(t, f.st)
			rec := f5ePost(t, f, f2gMakerA(), "return-1", `{"reason":"Cancel it"}`)
			decodeF2fProblem(t, rec, http.StatusConflict, "/version",
				string(domain.ReasonVersionInFlight))
			f5eAssertUnchanged(t, f.st, before)
		})
	}
	t.Run("amendment in flight while earlier version stands", func(t *testing.T) {
		t.Parallel()
		f := newF2fFixture(t)
		f5eSeedReturn(t, f.st, "original", "posted", 1)
		f5eInsertVersion(t, f.st, 2, "taxpayer_amendment", "handed_over", 1)
		before := f5eSnapshot(t, f.st)
		rec := f5ePost(t, f, f2gMakerA(), "return-1", `{"reason":"Cancel it"}`)
		decodeF2fProblem(t, rec, http.StatusConflict, "/version",
			string(domain.ReasonVersionInFlight))
		f5eAssertUnchanged(t, f.st, before)
	})
}

func TestF5eReturnWithoutStandingVersionCannotBeCancelled(t *testing.T) {
	t.Parallel()
	f := newF2fFixture(t)
	f5eSeedReturn(t, f.st, "", "", 0)
	before := f5eSnapshot(t, f.st)
	rec := f5ePost(t, f, f2gMakerA(), "return-1", `{"reason":"Cancel it"}`)
	decodeF2fProblem(t, rec, http.StatusConflict, "/version",
		string(domain.ReasonInvalidState))
	f5eAssertUnchanged(t, f.st, before)
}

func TestF5eSecondCancellationRequestIsRefusedAndWithdrawnAllowsAnother(t *testing.T) {
	t.Parallel()
	f := newF2fFixture(t)
	f5eSeedReturn(t, f.st, "original", "posted", 1)
	created := decodeF2fView(t, f5ePost(t, f, f2gMakerA(), "return-1",
		`{"reason":"First request"}`), http.StatusCreated)
	before := f5eSnapshot(t, f.st)
	rec := f5ePost(t, f, f2gMakerA(), "return-1", `{"reason":"Another request"}`)
	decodeF2fProblem(t, rec, http.StatusConflict, "/return",
		string(domain.ReasonRequestAlreadyOpen))
	f5eAssertUnchanged(t, f.st, before)

	_, err := f.st.Exec(t.Context(),
		`INSERT INTO request
		 (reference, kind, subject_kind, subject_reference, subject_revision, state,
		  proposed_by, office, payload, schedule, reason, revision)
		 VALUES ('request-direct', 'cancellation', 'return', 'return-1', 2, 'proposed',
		         'principal-maker-a', 'A', '{}'::jsonb, '{}'::jsonb, 'duplicate', 1)`)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" ||
		pgErr.ConstraintName != "request_open_subject_key" {
		t.Fatalf("direct second cancellation error = %v, want unique violation 23505", err)
	}
	if _, err := f.st.Exec(t.Context(),
		`UPDATE request SET state = 'sent_back' WHERE reference = $1`,
		created.Reference); err != nil {
		t.Fatalf("mark cancellation sent back: %v", err)
	}
	before = f5eSnapshot(t, f.st)
	rec = f5ePost(t, f, f2gMakerA(), "return-1", `{"reason":"While sent back"}`)
	decodeF2fProblem(t, rec, http.StatusConflict, "/return",
		string(domain.ReasonRequestAlreadyOpen))
	f5eAssertUnchanged(t, f.st, before)

	if _, err := f.st.Exec(t.Context(),
		`UPDATE request SET state = 'withdrawn' WHERE reference = $1`,
		created.Reference); err != nil {
		t.Fatalf("withdraw cancellation: %v", err)
	}
	second := decodeF2fView(t, f5ePost(t, f, f2gMakerA(), "return-1",
		`{"reason":"After withdrawal"}`), http.StatusCreated)
	if second.Reference == created.Reference || second.State != filing.RequestStateProposed {
		t.Fatalf("second cancellation request = %+v", second)
	}
	var count int
	if err := f.st.QueryRow(t.Context(),
		`SELECT count(*) FROM request WHERE kind = 'cancellation' AND subject_reference = 'return-1'`).
		Scan(&count); err != nil {
		t.Fatalf("count cancellation requests: %v", err)
	}
	if count != 2 {
		t.Fatalf("stored cancellation requests = %d, want 2", count)
	}
}
