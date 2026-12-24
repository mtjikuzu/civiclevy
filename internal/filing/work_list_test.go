package filing_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/approval"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type f5aFixture struct {
	*f2fFixture
}

func newF5aFixture(t *testing.T) *f5aFixture {
	t.Helper()
	f := newF2fFixture(t)
	f.pack.Filing.Approvals["cancellation"] = countrypack.ApprovalSchedule{
		Chain: []approval.Level{{Role: string(auth.RoleChecker), Minimum: 1}},
	}
	return &f5aFixture{f2fFixture: f}
}

func f5aSeedRegistration(t *testing.T, st *store.Store,
	registrationRef, obligationRef, tin, owner, office string,
) {
	t.Helper()
	insertFilingView(t, st, registrationRef, tin, owner, office, "vat")
	insertFilingObligation(t, st, f1eObligation{
		ref: obligationRef, registration: registrationRef,
		periodStart: "2026-12-15", opensOn: "2027-01-01",
		statutory: "2027-01-20", effective: "2027-01-20", state: "open",
	})
}

func f5aSeedRequest(t *testing.T, st *store.Store,
	reference, kind, subjectRef, proposedBy string, proposedAt time.Time,
) {
	t.Helper()
	schedule := `{"chain":[{"role":"checker","minimum":1}]}`
	payload := `{"requested_days":30,"current_due_date":"2027-01-20","proposed_due_date":"2027-02-19"}`
	if _, err := st.Exec(t.Context(),
		`INSERT INTO request
		 (reference, kind, subject_kind, subject_reference, subject_revision, state,
		  proposed_by, office, payload, schedule, reason, revision)
		 VALUES ($1, $2, 'obligation', $3, 1, 'proposed', $4, 'A',
		         $5::jsonb, $6::jsonb, 'seeded', 1)`,
		reference, kind, subjectRef, proposedBy, payload, schedule); err != nil {
		t.Fatalf("seed request %s: %v", reference, err)
	}
	if _, err := st.Exec(t.Context(),
		`INSERT INTO request_history
		 (request, sequence, from_state, to_state, cause, actor, recorded_at)
		 VALUES ($1, 1, '', 'proposed', 'proposed', $2, $3)`,
		reference, proposedBy, proposedAt.UTC()); err != nil {
		t.Fatalf("seed request history %s: %v", reference, err)
	}
}

func decodeF5aItems(t *testing.T, rec *httptest.ResponseRecorder) []filing.WorkItem {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", got)
	}
	var items []filing.WorkItem
	if err := json.Unmarshal(rec.Body.Bytes(), &items); err != nil {
		t.Fatalf("decode work items: %v; body=%s", err, rec.Body.String())
	}
	return items
}

func f5aList(t *testing.T, f *f5aFixture, actor auth.Principal,
	target string,
) *httptest.ResponseRecorder {
	t.Helper()
	return f2fCall(t, f.handler, actor, http.MethodGet, target, "")
}

func TestF5aCheckerSeesOnlyOpenRequestsInOfficeAndSegment(t *testing.T) {
	t.Parallel()
	f := newF5aFixture(t)
	expected := f5aSeedFourOfficeRequests(t, f)
	f.clock.Set(f2fStart.Add(48 * time.Hour))

	items := decodeF5aItems(t, f5aList(t, f, f1eCheckerA(), filing.FilingWorkPath))
	if len(items) != 3 {
		t.Fatalf("office A work list = %d items, want 3: %+v", len(items), items)
	}
	for _, item := range items {
		assertF5aOfficeAItem(t, item, expected)
		delete(expected, item.Reference)
	}
	if len(expected) != 0 {
		t.Fatalf("office A work list missed %v", expected)
	}
	assertF5aOnlyOfficeB(t, f)
	assertF5aWrongSegmentEmpty(t, f)
	assertF5aDecisionRemovesRequest(t, f, items[0].Reference)
}

func f5aSeedFourOfficeRequests(t *testing.T, f *f5aFixture) map[string]bool {
	t.Helper()
	f5aSeedRegistration(t, f.st, "typereg-a1", "ob-a1", "000000001", "principal-owner", "A")
	f5aSeedRegistration(t, f.st, "typereg-a2", "ob-a2", "000000002", "principal-owner", "A")
	f5aSeedRegistration(t, f.st, "typereg-a3", "ob-a3", "000000003", "principal-owner", "A")
	f5aSeedRegistration(t, f.st, "typereg-b1", "ob-b1", "000000004", "principal-owner2", "B")
	expected := make(map[string]bool)
	for _, tc := range []struct {
		obligation string
		actor      auth.Principal
		officeA    bool
	}{
		{"ob-a1", f1eOwner1(), true},
		{"ob-a2", f1eOwner1(), true},
		{"ob-a3", f1eOwner1(), true},
		{"ob-b1", f1eOwner2(), false},
	} {
		created := decodeF2fView(t, f2fCall(t, f.handler, tc.actor, http.MethodPost,
			"/api/v1/obligations/"+tc.obligation+"/extension-requests",
			`{"reason":"Additional time"}`), http.StatusCreated)
		if tc.officeA {
			expected[created.Reference] = true
		}
	}
	return expected
}

func assertF5aOfficeAItem(t *testing.T, item filing.WorkItem, expected map[string]bool) {
	t.Helper()
	if !expected[item.Reference] || item.Kind != "extension" || item.SubjectKind != "obligation" {
		t.Fatalf("office A work item = %+v", item)
	}
	if item.SubjectRevision != 1 || item.SubjectReference == "" || item.AgeDays != 2 {
		t.Fatalf("office A work item subject/age = %+v", item)
	}
	if item.ProposedBy != "principal-owner" || item.Office != "A" || !item.MayDecide || item.Reason != "" {
		t.Fatalf("office A work item decision = %+v", item)
	}
}

func assertF5aOnlyOfficeB(t *testing.T, f *f5aFixture) {
	t.Helper()
	officeB := decodeF5aItems(t, f5aList(t, f, f2gCheckerB(), filing.FilingWorkPath))
	if len(officeB) != 1 || officeB[0].SubjectReference != "ob-b1" ||
		officeB[0].Office != "B" || !officeB[0].MayDecide {
		t.Fatalf("office B work list = %+v, want only ob-b1", officeB)
	}
}

func assertF5aWrongSegmentEmpty(t *testing.T, f *f5aFixture) {
	t.Helper()
	wrongSegment := auth.Principal{
		ID: "principal-checker-large", Roles: []auth.Role{auth.RoleChecker},
		Office: "A", Offices: []auth.Office{"A"}, Segments: []string{"large"},
	}
	if got := decodeF5aItems(t, f5aList(t, f, wrongSegment, filing.FilingWorkPath)); len(got) != 0 {
		t.Fatalf("wrong-segment work list = %+v, want empty", got)
	}
}

func assertF5aDecisionRemovesRequest(t *testing.T, f *f5aFixture, approved string) {
	t.Helper()
	decided := f2fCall(t, f.handler, f1eCheckerA(), http.MethodPost,
		"/api/v1/filing-requests/"+approved+"/decision", `{"decision":"approve"}`)
	decodeF2fView(t, decided, http.StatusOK)
	afterDecision := decodeF5aItems(t, f5aList(t, f, f1eCheckerA(), filing.FilingWorkPath))
	if len(afterDecision) != 2 {
		t.Fatalf("work list after decision = %d items, want 2", len(afterDecision))
	}
	for _, item := range afterDecision {
		if item.Reference == approved {
			t.Fatalf("decided request %s remained on the work list", approved)
		}
	}
}

func TestF5aWorkListMarksProposerContributorAndRoleRestrictions(t *testing.T) {
	t.Parallel()
	f := newF5aFixture(t)
	f5aSeedRegistration(t, f.st, "typereg-own", "ob-own", "000000011", "principal-owner", "A")
	f5aSeedRegistration(t, f.st, "typereg-contrib", "ob-contrib", "000000012", "principal-owner", "A")
	f5aSeedRegistration(t, f.st, "typereg-other", "ob-other", "000000013", "principal-owner", "A")

	f5aSeedRequest(t, f.st, "request-own", "extension", "ob-own",
		"principal-checker-a", f2fStart)
	f5aSeedRequest(t, f.st, "request-contrib", "extension", "ob-contrib",
		"principal-owner", f2fStart.Add(time.Hour))
	f5aSeedRequest(t, f.st, "request-other", "extension", "ob-other",
		"principal-maker-a", f2fStart.Add(2*time.Hour))
	if _, err := f.st.Exec(t.Context(),
		`INSERT INTO request_contributor (request, principal)
		 VALUES ('request-contrib', 'principal-checker-a')`); err != nil {
		t.Fatalf("seed contributor: %v", err)
	}

	checkerItems := decodeF5aItems(t, f5aList(t, f, f1eCheckerA(), filing.FilingWorkPath))
	if len(checkerItems) != 3 {
		t.Fatalf("checker work list = %d items, want 3", len(checkerItems))
	}
	byRef := make(map[string]filing.WorkItem, len(checkerItems))
	for _, item := range checkerItems {
		byRef[item.Reference] = item
	}
	assertF5aMayDecide(t, byRef["request-own"], false, "separation_of_duties")
	assertF5aMayDecide(t, byRef["request-contrib"], false, "separation_of_duties")
	assertF5aMayDecide(t, byRef["request-other"], true, "")

	makerItems := decodeF5aItems(t, f5aList(t, f, f2gMakerA(), filing.FilingWorkPath))
	if len(makerItems) != 3 {
		t.Fatalf("maker work list = %d items, want 3", len(makerItems))
	}
	byRef = make(map[string]filing.WorkItem, len(makerItems))
	for _, item := range makerItems {
		byRef[item.Reference] = item
	}
	assertF5aMayDecide(t, byRef["request-own"], false, "role_missing")
	assertF5aMayDecide(t, byRef["request-contrib"], false, "role_missing")
	assertF5aMayDecide(t, byRef["request-other"], false, "separation_of_duties")
}

func assertF5aMayDecide(t *testing.T, item filing.WorkItem, mayDecide bool, reason string) {
	t.Helper()
	if item.MayDecide != mayDecide || item.Reason != reason {
		t.Fatalf("work item %+v = may_decide %v reason %q, want %v %q",
			item, item.MayDecide, item.Reason, mayDecide, reason)
	}
}

func TestF5aWorkListRefusesApplicantInvalidKindAndWrongMethod(t *testing.T) {
	t.Parallel()
	f := newF5aFixture(t)
	f5aSeedRegistration(t, f.st, "typereg-a1", "ob-a1", "000000021", "principal-owner", "A")
	f5aSeedRequest(t, f.st, "request-ext", "extension", "ob-a1",
		"principal-owner", f2fStart)
	f5aSeedRequest(t, f.st, "request-cancel", "cancellation", "ob-a1",
		"principal-maker-a", f2fStart.Add(time.Hour))
	before := f2fSnapshot(t, f.st)

	legal := auth.Principal{
		ID: "principal-legal", Roles: []auth.Role{auth.RoleLegalOfficer},
		Office: "A", Offices: []auth.Office{"A"}, Segments: []string{"small"},
	}
	for _, tc := range []struct {
		name   string
		actor  auth.Principal
		method string
		target string
		status int
		ptr    string
		reason string
	}{
		{"applicant", f1eOwner1(), http.MethodGet, filing.FilingWorkPath,
			http.StatusForbidden, "/roles", string(domain.ReasonRoleMissing)},
		{"legal officer", legal, http.MethodGet, filing.FilingWorkPath,
			http.StatusForbidden, "/roles", string(domain.ReasonRoleMissing)},
		{"unknown kind", f1eCheckerA(), http.MethodGet, filing.FilingWorkPath + "?kind=unknown",
			http.StatusUnprocessableEntity, "/kind", "not_a_choice"},
		{"wrong method", f1eCheckerA(), http.MethodPost, filing.FilingWorkPath,
			http.StatusMethodNotAllowed, "", ""},
		{"unknown path", f1eCheckerA(), http.MethodGet, filing.FilingWorkPath + "/extra",
			http.StatusNotFound, "", ""},
	} {
		body := ""
		if tc.method == http.MethodPost {
			body = `{}`
		}
		rec := f2fCall(t, f.handler, tc.actor, tc.method, tc.target, body)
		decodeF2fProblem(t, rec, tc.status, tc.ptr, tc.reason)
		if tc.method == http.MethodPost && rec.Header().Get("Allow") != http.MethodGet {
			t.Fatalf("%s Allow = %q, want GET", tc.name, rec.Header().Get("Allow"))
		}
		assertF2fUnchanged(t, f.st, before)
	}
	rec := f2fCall(t, f.handler, auth.Principal{}, http.MethodGet, filing.FilingWorkPath, "")
	decodeF2fProblem(t, rec, http.StatusUnauthorized, "", "")
	assertF2fUnchanged(t, f.st, before)

	all := decodeF5aItems(t, f5aList(t, f, f1eCheckerA(), filing.FilingWorkPath))
	if len(all) != 2 {
		t.Fatalf("unfiltered work list = %d items, want 2", len(all))
	}
	extensions := decodeF5aItems(t, f5aList(t, f, f1eCheckerA(),
		filing.FilingWorkPath+"?kind=extension"))
	if len(extensions) != 1 || extensions[0].Reference != "request-ext" ||
		extensions[0].Kind != "extension" {
		t.Fatalf("extension work list = %+v", extensions)
	}
	cancellations := decodeF5aItems(t, f5aList(t, f, f1eCheckerA(),
		filing.FilingWorkPath+"?kind=cancellation"))
	if len(cancellations) != 1 || cancellations[0].Reference != "request-cancel" ||
		cancellations[0].Kind != "cancellation" {
		t.Fatalf("cancellation work list = %+v", cancellations)
	}
}

func TestF5aWorkListShowsTransferredRequestToBothOffices(t *testing.T) {
	t.Parallel()
	f := newF5aFixture(t)
	f5aSeedRegistration(t, f.st, "typereg-t", "ob-t", "000000031", "principal-owner", "A")
	created := decodeF2fView(t, f2fCall(t, f.handler, f1eOwner1(), http.MethodPost,
		"/api/v1/obligations/ob-t/extension-requests", `{"reason":"Additional time"}`),
		http.StatusCreated)
	if _, err := f.st.Exec(t.Context(),
		`UPDATE registration_view SET office = 'B' WHERE registration_reference = 'typereg-t'`); err != nil {
		t.Fatalf("transfer registration: %v", err)
	}
	for _, actor := range []auth.Principal{f1eCheckerA(), f2gCheckerB()} {
		items := decodeF5aItems(t, f5aList(t, f, actor, filing.FilingWorkPath))
		if len(items) != 1 || items[0].Reference != created.Reference ||
			!items[0].MayDecide || items[0].Reason != "" {
			t.Fatalf("transferred work list for office %s = %+v", actor.Office, items)
		}
	}
	officeC := auth.Principal{
		ID: "principal-checker-c", Roles: []auth.Role{auth.RoleChecker},
		Office: "C", Offices: []auth.Office{"C"}, Segments: []string{"small"},
	}
	if got := decodeF5aItems(t, f5aList(t, f, officeC, filing.FilingWorkPath)); len(got) != 0 {
		t.Fatalf("office C work list = %+v, want empty", got)
	}
}
