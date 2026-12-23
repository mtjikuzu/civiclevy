package registration

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func TestE15jSupervisorCannotEscalateOwnCapture(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	draft := createDraft(t, s, tokenMakerA, "individual", "full", validIndividual())
	assertStatus(t, submitDraft(t, s, tokenMakerA, draft.Reference, 1, ""), http.StatusOK)
	for _, tc := range []struct {
		name, token string
		status      int
		state       string
		escalations int64
	}{
		{"maker lacks escalation role", tokenMakerA, http.StatusForbidden, StateSubmitted, 0},
		{"independent checker escalates", tokenCheckerA, http.StatusOK, StateHeld, 1},
	} {
		rec := s.request(t, tc.token, http.MethodPost, "/api/v1/registrations/"+draft.Reference+"/escalate", actionBody(t, 1, "Review ownership"), "")
		assertStatus(t, rec, tc.status)
		assertSeniorState(t, s, draft.Reference, tc.state, actionEscalated, tc.escalations)
	}
}

func assertSeniorState(t *testing.T, s *testServer, ref, state, action string, count int64) {
	t.Helper()
	app, found, err := loadApplication(t.Context(), s.store, ref, false)
	requireTrue(t, "application available", found && err == nil)
	requireEqual(t, "state", app.State, state)
	requireEqual(t, "senior hold", containsHold(app.Holds, HoldSeniorReview), state == StateHeld)
	requireEqual(t, action, scalarInt(t, s.store, "SELECT count(*) FROM history_record WHERE target=$1 AND action=$2", ref, action), count)
}

func escalateFull(t *testing.T, s *testServer) string {
	t.Helper()
	ref := completeSubmittedIndividual(t, s)
	rec := s.request(t, tokenCheckerA, http.MethodPost, "/api/v1/registrations/"+ref+"/escalate", actionBody(t, 1, "Review ownership"), "")
	assertStatus(t, rec, http.StatusOK)
	assertSeniorState(t, s, ref, StateHeld, actionEscalated, 1)
	return ref
}

func approveHTTP(t *testing.T, s *testServer, token, ref string) *httptest.ResponseRecorder {
	t.Helper()
	return s.request(t, token, http.MethodPost, "/api/v1/registrations/"+ref+"/approve", approveBody(t, 1), "")
}

func seniorQueueRefs(t *testing.T, s *testServer, token string) []string {
	t.Helper()
	rec := s.request(t, token, http.MethodGet, "/api/v1/registrations/senior-queue", "", "")
	assertStatus(t, rec, http.StatusOK)
	var apps []Application
	if err := json.Unmarshal(rec.Body.Bytes(), &apps); err != nil {
		t.Fatalf("decode senior queue %q: %v", rec.Body.String(), err)
	}
	refs := make([]string, 0, len(apps))
	for _, app := range apps {
		refs = append(refs, app.Reference)
	}
	return refs
}

func TestE15jRepeatedSeniorApprovalLeavesOnePartial(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ref := escalateFull(t, s)
	for _, step := range []struct {
		name, token string
		status      int
		partial     int64
	}{
		{"plain checker is not a senior approver", tokenCheckerA, http.StatusForbidden, 0},
		{"contributor cannot approve own escalation", tokenSeniorAsChecker, http.StatusForbidden, 0},
		{"first senior approval is partial", tokenSeniorA1, http.StatusOK, 1},
		{"same senior approving again is refused", tokenSeniorA1, http.StatusForbidden, 1},
	} {
		assertStatus(t, approveHTTP(t, s, step.token, ref), step.status)
		assertSeniorState(t, s, ref, StateHeld, actionPartial, step.partial)
		requireEqual(t, step.name+": no issue", scalarInt(t, s.store, "SELECT count(*) FROM taxpayer"), int64(0))
	}
}

func TestE15jTwoSeniorApproversIssueOneTIN(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ref := escalateFull(t, s)
	for _, step := range []struct {
		token, state string
		issued       int64
	}{
		{tokenSeniorA1, StateHeld, 0}, {tokenSeniorA2, StateCompleted, 1},
	} {
		requireEqual(t, "senior queue", strings.Join(seniorQueueRefs(t, s, step.token), ","), ref)
		assertStatus(t, approveHTTP(t, s, step.token, ref), http.StatusOK)
		assertSeniorState(t, s, ref, step.state, actionPartial, 1)
		requireEqual(t, "taxpayers", scalarInt(t, s.store, "SELECT count(*) FROM taxpayer"), step.issued)
		requireEqual(t, "TINs", scalarInt(t, s.store, "SELECT count(DISTINCT tin) FROM taxpayer"), step.issued)
		requireEqual(t, "completion", scalarInt(t, s.store, "SELECT count(*) FROM history_record WHERE target=$1 AND action=$2", ref, ActionCompleted), step.issued)
	}
}

func TestE15jEscalationRules(t *testing.T) {
	t.Parallel()
	rules := countrypack.SeniorReviewRules{Minimum: 5, Maximum: 1000}
	revision := 1
	for _, tc := range []struct {
		state  string
		length int
		valid  bool
	}{
		{StateDraft, 5, false}, {StateSubmitted, 4, false}, {StateSubmitted, 5, true}, {StateHeld, 1000, true}, {StateHeld, 1001, false}, {StateCompleted, 5, false},
	} {
		reason := strings.Repeat("é", tc.length)
		_, err := escalationReason(Application{State: tc.state, Revision: 1}, ReasonRequest{Revision: &revision, Reason: &reason}, rules)
		requireEqual(t, tc.state, err == nil, tc.valid)
	}
}

func TestE15jSingleApprovalStaysInOffice(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	s.pack.SeniorReview.DualSignOff["full"] = false
	ref := escalateFull(t, s)
	for _, step := range []struct {
		token  string
		queue  int
		status int
		state  string
	}{
		{tokenSeniorB, 0, http.StatusNotFound, StateHeld}, {tokenSeniorA1, 1, http.StatusOK, StateCompleted},
	} {
		requireEqual(t, "office queue", len(seniorQueueRefs(t, s, step.token)), step.queue)
		assertStatus(t, approveHTTP(t, s, step.token, ref), step.status)
		assertSeniorState(t, s, ref, step.state, actionPartial, 0)
	}
}

func TestE15jEscalatedMatchStillNeedsResolution(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	completeSubmittedIndividual(t, s)
	draft := createDraft(t, s, tokenOther, "individual", "full", individualWith("000000001", "Ada", "Lovelace"))
	assertStatus(t, submitDraft(t, s, tokenOther, draft.Reference, 1, ""), http.StatusOK)
	rec := s.request(t, tokenCheckerA, http.MethodPost, "/api/v1/registrations/"+draft.Reference+"/escalate", actionBody(t, 1, "Check identity"), "")
	assertStatus(t, rec, http.StatusOK)
	requireTrue(t, "duplicate remains", containsHold(decodeApp(t, rec).Holds, HoldPossibleMatch))
	for _, step := range []struct {
		token  string
		status int
	}{
		{tokenCheckerA, http.StatusForbidden}, {tokenSeniorA1, http.StatusConflict},
	} {
		assertStatus(t, approveHTTP(t, s, step.token, draft.Reference), step.status)
		assertSeniorState(t, s, draft.Reference, StateHeld, actionPartial, 0)
	}
}
