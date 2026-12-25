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

const f5cChangedFields = `{"box_01_std_sales":"250000.00","box_02_output_vat":"25000.00",` +
	`"box_03_input_vat":"12000.00","box_04_import_vat":"1000.00","box_05_net_tax_due":"12000.00"}`

const f5cChangeBody = `{"reason":"  Correct input VAT  ","fields":` + f5cChangedFields + `}`

type f5cFixture struct {
	t       *testing.T
	handler http.Handler
	st      *store.Store
	ref     string
}

func newF5cFixture(t *testing.T) *f5cFixture {
	t.Helper()
	_, st, ref := f2iPostedReturn(t)
	return &f5cFixture{
		t: t, st: st, ref: ref,
		handler: filing.NewRequestHandler(st, f1iPack(t), f1iClock()),
	}
}

func f5cRevisionPath(ref string) string {
	return "/api/v1/returns/" + ref + "/revision-requests"
}

func (f *f5cFixture) post(actor auth.Principal, body string) *httptest.ResponseRecorder {
	f.t.Helper()
	return f2fCall(f.t, f.handler, actor, http.MethodPost, f5cRevisionPath(f.ref), body)
}

func f5cPostCreated(t *testing.T, f *f5cFixture, body string) filing.RequestView {
	t.Helper()
	rec := f.post(f2gMakerA(), body)
	view := decodeF2fView(t, rec, http.StatusCreated)
	if got := rec.Header().Get("Location"); got != "/api/v1/filing-requests/"+view.Reference {
		t.Fatalf("Location = %q, want filing request location", got)
	}
	return view
}

func f5cReturnPins(t *testing.T, st *store.Store, ref string) (int, int) {
	t.Helper()
	var returnRev, versionRev int
	if err := st.QueryRow(t.Context(),
		`SELECT tr.revision, v.revision FROM tax_return tr
		 JOIN return_version v ON v."return" = tr.reference AND v.version_no = tr.standing_version
		 WHERE tr.reference = $1`, ref).Scan(&returnRev, &versionRev); err != nil {
		t.Fatalf("read return pins: %v", err)
	}
	return returnRev, versionRev
}

func f5cAssertCreatedView(t *testing.T, view filing.RequestView, ref string,
	returnRev, versionRev int,
) {
	t.Helper()
	if !strings.HasPrefix(view.Reference, "request-") ||
		view.Kind != filing.RequestKindOfficerRevision ||
		view.SubjectKind != filing.RequestSubjectReturn ||
		view.SubjectReference != ref ||
		view.SubjectRevision != returnRev ||
		view.State != filing.RequestStateProposed ||
		view.ProposedBy != "principal-maker-a" ||
		view.Office != "A" ||
		view.Reason != "Correct input VAT" ||
		view.Revision != 1 ||
		view.Version != 1 ||
		view.VersionRevision != versionRev ||
		len(view.History) != 1 {
		t.Fatalf("created officer revision request = %+v", view)
	}
	assertF2fHistoryRow(t, view.History[0], 1, "", "proposed", "proposed",
		"principal-maker-a")
}

func f5cAssertProposedFields(t *testing.T, fields map[string]json.RawMessage) {
	t.Helper()
	if len(fields) != 5 ||
		string(fields["box_01_std_sales"]) != `"250000.00"` ||
		string(fields["box_02_output_vat"]) != `"25000.00"` ||
		string(fields["box_03_input_vat"]) != `"12000.00"` ||
		string(fields["box_04_import_vat"]) != `"1000.00"` ||
		string(fields["box_05_net_tax_due"]) != `"12000.00"` {
		t.Fatalf("proposed fields = %v", fields)
	}
}

func f5cAssertStoredRequest(t *testing.T, st *store.Store, requestRef string,
	versionRev int,
) {
	t.Helper()
	var schedule, payload string
	if err := st.QueryRow(t.Context(),
		`SELECT schedule::text, payload::text FROM request WHERE reference = $1`,
		requestRef).Scan(&schedule, &payload); err != nil {
		t.Fatalf("read officer revision request: %v", err)
	}
	if !strings.Contains(schedule, `"checker"`) {
		t.Fatalf("officer revision schedule = %s, want checker chain", schedule)
	}
	var pinned filing.OfficerRevisionPayload
	if err := json.Unmarshal([]byte(payload), &pinned); err != nil {
		t.Fatalf("decode officer revision payload: %v; payload=%s", err, payload)
	}
	if pinned.Version != 1 || pinned.VersionRevision != versionRev {
		t.Fatalf("officer revision payload = %+v, want version 1 revision %d",
			pinned, versionRev)
	}
	f5cAssertProposedFields(t, pinned.Content.Fields)
}

func f5cRequestCount(t *testing.T, st *store.Store) int {
	t.Helper()
	var count int
	if err := st.QueryRow(t.Context(),
		`SELECT count(*) FROM request WHERE kind = 'officer_revision'`).Scan(&count); err != nil {
		t.Fatalf("count officer revision requests: %v", err)
	}
	return count
}

func f5cAssertRefusalsUnchanged(t *testing.T, st *store.Store,
	requestBefore, returnBefore string,
) {
	t.Helper()
	if got := f5eSnapshot(t, st); got != requestBefore {
		t.Fatalf("refusal changed request state:\nbefore=%s\nafter=%s", requestBefore, got)
	}
	if got := f2iSnapshot(t, st); got != returnBefore {
		t.Fatalf("refusal changed return state:\nbefore=%s\nafter=%s", returnBefore, got)
	}
}

func TestF5cMakerProposesOfficerRevisionLeavingReturnUnchanged(t *testing.T) {
	t.Parallel()
	f := newF5cFixture(t)
	returnBefore := f2iSnapshot(t, f.st)

	created := f5cPostCreated(t, f, f5cChangeBody)
	returnRev, versionRev := f5cReturnPins(t, f.st, f.ref)
	f5cAssertCreatedView(t, created, f.ref, returnRev, versionRev)
	f5cAssertProposedFields(t, created.Fields)
	f5cAssertStoredRequest(t, f.st, created.Reference, versionRev)
	if got := f5cRequestCount(t, f.st); got != 1 {
		t.Fatalf("stored officer revision requests = %d, want 1", got)
	}
	if got := f2iSnapshot(t, f.st); got != returnBefore {
		t.Fatalf("proposing a revision changed the return:\nbefore=%s\nafter=%s",
			returnBefore, got)
	}
}

func TestF5cRefusesUnchangedOfficerRevision(t *testing.T) {
	t.Parallel()
	f := newF5cFixture(t)
	requestBefore := f5eSnapshot(t, f.st)
	returnBefore := f2iSnapshot(t, f.st)

	for _, body := range []string{
		`{"reason":"No change","fields":` + f1jCleanDraft + `}`,
		`{"reason":"No change","fields":{"box_03_input_vat":"9000.00"}}`,
		`{"reason":"No change","fields":{}}`,
	} {
		rec := f.post(f2gMakerA(), body)
		decodeF2fProblem(t, rec, http.StatusConflict, "/fields",
			string(domain.ReasonNothingChanged))
		f5cAssertRefusalsUnchanged(t, f.st, requestBefore, returnBefore)
	}
	if got := f5cRequestCount(t, f.st); got != 0 {
		t.Fatalf("unchanged revision stored %d requests, want 0", got)
	}
}

func TestF5cPartialOfficerRevisionMergesStandingContent(t *testing.T) {
	t.Parallel()
	f := newF5cFixture(t)
	returnBefore := f2iSnapshot(t, f.st)

	created := f5cPostCreated(t, f,
		`{"reason":"Raise input VAT","fields":{"box_03_input_vat":"12000.00"}}`)
	if len(created.Fields) != 5 ||
		string(created.Fields["box_03_input_vat"]) != `"12000.00"` ||
		string(created.Fields["box_01_std_sales"]) != `"250000.00"` ||
		string(created.Fields["box_05_net_tax_due"]) != `"15000.00"` {
		t.Fatalf("merged proposed fields = %v", created.Fields)
	}
	if got := f2iSnapshot(t, f.st); got != returnBefore {
		t.Fatalf("proposing a partial revision changed the return:\nbefore=%s\nafter=%s",
			returnBefore, got)
	}
}

func TestF5cSecondOfficerRevisionRequestIsRefused(t *testing.T) {
	t.Parallel()
	f := newF5cFixture(t)
	created := f5cPostCreated(t, f, `{"reason":"First revision","fields":`+f5cChangedFields+`}`)
	requestBefore := f5eSnapshot(t, f.st)
	returnBefore := f2iSnapshot(t, f.st)

	rec := f.post(f2gMakerA(), `{"reason":"Another revision","fields":`+f1jCleanDraft+`}`)
	decodeF2fProblem(t, rec, http.StatusConflict, "/return",
		string(domain.ReasonRequestAlreadyOpen))
	f5cAssertRefusalsUnchanged(t, f.st, requestBefore, returnBefore)
	if got := f5cRequestCount(t, f.st); got != 1 {
		t.Fatalf("stored officer revision requests = %d, want 1", got)
	}
	if created.Reference == "" {
		t.Fatal("first officer revision request has no reference")
	}
}

func f5cAssertDirectDuplicateRefused(t *testing.T, st *store.Store, returnRef string) {
	t.Helper()
	_, err := st.Exec(t.Context(),
		`INSERT INTO request
		 (reference, kind, subject_kind, subject_reference, subject_revision, state,
		  proposed_by, office, payload, schedule, reason, revision)
		 VALUES ('request-direct', 'officer_revision', 'return', $1, 2, 'proposed',
		         'principal-maker-a', 'A', '{}'::jsonb, '{}'::jsonb, 'duplicate', 1)`,
		returnRef)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" ||
		pgErr.ConstraintName != "request_open_subject_key" {
		t.Fatalf("direct second officer revision error = %v, want unique violation 23505", err)
	}
}

func TestF5cOfficerRevisionRequestIsUniqueAndReopenable(t *testing.T) {
	t.Parallel()
	f := newF5cFixture(t)
	created := f5cPostCreated(t, f, `{"reason":"First revision","fields":`+f5cChangedFields+`}`)
	f5cAssertDirectDuplicateRefused(t, f.st, f.ref)

	if _, err := f.st.Exec(t.Context(),
		`UPDATE request SET state = 'sent_back' WHERE reference = $1`,
		created.Reference); err != nil {
		t.Fatalf("mark officer revision sent back: %v", err)
	}
	requestBefore := f5eSnapshot(t, f.st)
	returnBefore := f2iSnapshot(t, f.st)
	rec := f.post(f2gMakerA(), `{"reason":"While sent back","fields":`+f5cChangedFields+`}`)
	decodeF2fProblem(t, rec, http.StatusConflict, "/return",
		string(domain.ReasonRequestAlreadyOpen))
	f5cAssertRefusalsUnchanged(t, f.st, requestBefore, returnBefore)

	if _, err := f.st.Exec(t.Context(),
		`UPDATE request SET state = 'withdrawn' WHERE reference = $1`,
		created.Reference); err != nil {
		t.Fatalf("withdraw officer revision: %v", err)
	}
	second := f5cPostCreated(t, f, `{"reason":"After withdrawal","fields":`+f5cChangedFields+`}`)
	if second.Reference == created.Reference {
		t.Fatalf("second officer revision reused reference %s", created.Reference)
	}
	if got := f5cRequestCount(t, f.st); got != 2 {
		t.Fatalf("stored officer revision requests = %d, want 2", got)
	}
}

func TestF5cRevisionRequestRefusesBadInputAndAuthorization(t *testing.T) {
	t.Parallel()
	f := newF5cFixture(t)
	requestBefore := f5eSnapshot(t, f.st)
	returnBefore := f2iSnapshot(t, f.st)
	for _, tc := range f5cBadInputCases(f.ref) {
		rec := f2fCall(t, f.handler, tc.actor, http.MethodPost, tc.target, tc.body)
		decodeF2fProblem(t, rec, tc.status, tc.pointer, tc.reason)
		f5cAssertRefusalsUnchanged(t, f.st, requestBefore, returnBefore)
	}
	rec := f2fCall(t, f.handler, auth.Principal{}, http.MethodPost,
		f5cRevisionPath(f.ref), f5cChangeBody)
	decodeF2fProblem(t, rec, http.StatusUnauthorized, "", "")
	f5cAssertRefusalsUnchanged(t, f.st, requestBefore, returnBefore)
	wrongMethod := f2fCall(t, f.handler, f2gMakerA(), http.MethodGet,
		f5cRevisionPath(f.ref), "")
	if wrongMethod.Code != http.StatusMethodNotAllowed ||
		wrongMethod.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("wrong method status = %d allow=%q",
			wrongMethod.Code, wrongMethod.Header().Get("Allow"))
	}
	f5cAssertRefusalsUnchanged(t, f.st, requestBefore, returnBefore)
}

type f5cBadInput struct {
	name    string
	actor   auth.Principal
	target  string
	body    string
	status  int
	pointer string
	reason  string
}

func f5cBadInputCases(ref string) []f5cBadInput {
	path := f5cRevisionPath(ref)
	longReason := `{"reason":"` + strings.Repeat("x", 501) + `","fields":{}}`
	return []f5cBadInput{
		{"applicant", f1eOwner1(), path, f5cChangeBody,
			http.StatusForbidden, "/roles", string(domain.ReasonRoleMissing)},
		{"checker", f1eCheckerA(), path, f5cChangeBody,
			http.StatusForbidden, "/roles", string(domain.ReasonRoleMissing)},
		{"other office", f5eMakerB(), path, f5cChangeBody,
			http.StatusForbidden, "/office", string(domain.ReasonOfficeScope)},
		{"other segment", f5eMakerOtherSegment(), path, f5cChangeBody,
			http.StatusForbidden, "/office", string(domain.ReasonOfficeScope)},
		{"absent reason", f2gMakerA(), path, `{"fields":{}}`,
			http.StatusUnprocessableEntity, "/reason", "reason_required"},
		{"blank reason", f2gMakerA(), path, `{"reason":"   ","fields":{}}`,
			http.StatusUnprocessableEntity, "/reason", "reason_required"},
		{"long reason", f2gMakerA(), path, longReason,
			http.StatusUnprocessableEntity, "/reason", "too_long"},
		{"absent fields", f2gMakerA(), path, `{"reason":"Fix it"}`,
			http.StatusUnprocessableEntity, "/fields", "required"},
		{"unknown field", f2gMakerA(), path,
			`{"reason":"Fix it","fields":{"box_99":"1.00"}}`,
			http.StatusUnprocessableEntity, "/fields/box_99", "unknown_field"},
		{"excess precision", f2gMakerA(), path,
			`{"reason":"Fix it","fields":{"box_03_input_vat":"10.005"}}`,
			http.StatusUnprocessableEntity, "/fields/box_03_input_vat", "excess_precision"},
		{"wrong type", f2gMakerA(), path,
			`{"reason":"Fix it","fields":{"box_03_input_vat":12000}}`,
			http.StatusUnprocessableEntity, "/fields/box_03_input_vat", "wrong_type"},
		{"unknown schedule", f2gMakerA(), path,
			`{"reason":"Fix it","fields":{"box_03_input_vat":"12000.00"},"schedules":{"nope":[]}}`,
			http.StatusUnprocessableEntity, "/schedules/nope", "unknown_field"},
		{"malformed body", f2gMakerA(), path, `{`,
			http.StatusBadRequest, "", ""},
		{"unknown return", f2gMakerA(), f5cRevisionPath("return-missing"), f5cChangeBody,
			http.StatusNotFound, "", ""},
	}
}

func TestF5cRevisionRequestRefusesStaleRegistrationView(t *testing.T) {
	t.Parallel()
	f := newF5cFixture(t)
	if _, err := f.st.Exec(t.Context(),
		`UPDATE registration_view SET view_state = $2 WHERE registration_reference = $1`,
		f1sRegistration, filing.ViewStale); err != nil {
		t.Fatalf("mark view stale: %v", err)
	}
	requestBefore := f5eSnapshot(t, f.st)
	returnBefore := f2iSnapshot(t, f.st)
	rec := f.post(f2gMakerA(), f5cChangeBody)
	decodeF2fProblem(t, rec, http.StatusConflict, "/registration_reference",
		string(domain.ReasonRegistrationViewNotReady))
	f5cAssertRefusalsUnchanged(t, f.st, requestBefore, returnBefore)
}

func TestF5cRevisionRequestRefusesVersionInFlightOrUnpostedReturn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		kind  string
		state string
		stand int
		want  string
	}{
		{"submitted", "original", "submitted", 1, string(domain.ReasonVersionInFlight)},
		{"handed over", "original", "handed_over", 1, string(domain.ReasonVersionInFlight)},
		{"no standing version", "", "", 0, string(domain.ReasonInvalidState)},
		{"rejected standing", "original", "rejected", 1, string(domain.ReasonInvalidState)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newF2fFixture(t)
			f5eSeedReturn(t, f.st, tc.kind, tc.state, tc.stand)
			requestBefore := f5eSnapshot(t, f.st)
			returnBefore := f2iSnapshot(t, f.st)
			rec := f2fCall(t, f.handler, f2gMakerA(), http.MethodPost,
				f5cRevisionPath("return-1"), f5cChangeBody)
			decodeF2fProblem(t, rec, http.StatusConflict, "/version", tc.want)
			f5cAssertRefusalsUnchanged(t, f.st, requestBefore, returnBefore)
		})
	}
}
