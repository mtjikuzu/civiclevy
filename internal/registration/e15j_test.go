package registration

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestE15jSupervisorCannotEscalateOwnCapture(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	draft := createDraft(t, s, tokenMakerA, "individual", "full", validIndividual())
	assertStatus(t, submitDraft(t, s, tokenMakerA, draft.Reference, 1, ""), http.StatusOK)
	reason, revision := "Review ownership", 1
	for _, token := range []string{tokenMakerA, tokenCheckerA} {
		actor := testPrincipals()[token]
		actor.Roles = []auth.Role{auth.RoleSupervisor}
		_, err := s.svc.Escalate(t.Context(), actor, token, draft.Reference, ReasonRequest{Revision: &revision, Reason: &reason})
		own := token == tokenMakerA
		requireTrue(t, "contributor refused", (own && errors.Is(err, domain.ErrForbidden)) || (!own && err == nil))
		state, count := StateHeld, int64(1)
		if own {
			state, count = StateSubmitted, 0
		}
		assertSeniorState(t, s, draft.Reference, state, actionEscalated, count)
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

func seniorActor(id string) auth.Principal {
	actor := testPrincipals()[tokenCheckerA]
	actor.ID = domain.PrincipalID(id)
	actor.Roles = []auth.Role{auth.RoleSeniorApprover}
	return actor
}

func TestE15jRepeatedSeniorApprovalLeavesOnePartial(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ref := escalateFull(t, s)
	revision := 1
	for _, step := range []struct {
		actor   auth.Principal
		partial int64
		refused bool
	}{
		{testPrincipals()[tokenCheckerA], 0, true},
		{seniorActor("principal-checker-a"), 0, true},
		{seniorActor("first"), 1, false},
		{seniorActor("first"), 1, true},
	} {
		_, err := s.svc.Approve(t.Context(), step.actor, "approve", ref, ApproveRequest{Revision: &revision})
		requireTrue(t, "approval outcome", (step.refused && errors.Is(err, domain.ErrForbidden)) || (!step.refused && err == nil))
		assertSeniorState(t, s, ref, StateHeld, actionPartial, step.partial)
		requireEqual(t, "no issue", scalarInt(t, s.store, "SELECT count(*) FROM taxpayer"), int64(0))
	}
}

func TestE15jTwoSeniorApproversIssueOneTIN(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ref := escalateFull(t, s)
	revision := 1
	for _, step := range []struct {
		id, state string
		issued    int64
	}{
		{"first", StateHeld, 0}, {"second", StateCompleted, 1},
	} {
		actor := seniorActor(step.id)
		queue, err := s.svc.SeniorQueue(t.Context(), actor, "queue")
		requireTrue(t, "senior queue", err == nil && len(queue) == 1 && queue[0].Reference == ref)
		_, err = s.svc.Approve(t.Context(), actor, step.id, ref, ApproveRequest{Revision: &revision})
		if err != nil {
			t.Fatal(err)
		}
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
	revision := 1
	for _, step := range []struct {
		office auth.Office
		size   int
		state  string
	}{
		{"B", 0, StateHeld}, {"A", 1, StateCompleted},
	} {
		actor := seniorActor("reviewer")
		actor.Office, actor.Offices = step.office, []auth.Office{step.office}
		queue, err := s.svc.SeniorQueue(t.Context(), actor, "queue")
		requireTrue(t, "office queue", err == nil && len(queue) == step.size)
		_, err = s.svc.Approve(t.Context(), actor, "approve", ref, ApproveRequest{Revision: &revision})
		if step.size == 0 {
			requireTrue(t, "other office concealed", errors.Is(err, domain.ErrNotFound))
		} else if err != nil {
			t.Fatal(err)
		}
		assertSeniorState(t, s, ref, step.state, actionPartial, 0)
	}
}

func TestE15jEscalatedMatchStillNeedsResolution(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	completeSubmittedIndividual(t, s)
	draft := createDraft(t, s, tokenOther, "individual", "full", individualWith("000000001", "Ada", "Lovelace"))
	assertStatus(t, submitDraft(t, s, tokenOther, draft.Reference, 1, ""), http.StatusOK)
	reason, revision := "Check identity", 1
	app, err := s.svc.Escalate(t.Context(), testPrincipals()[tokenCheckerA], "escalate", draft.Reference, ReasonRequest{Revision: &revision, Reason: &reason})
	if err != nil {
		t.Fatal(err)
	}
	requireTrue(t, "duplicate remains", containsHold(app.Holds, HoldPossibleMatch))
	for _, step := range []struct {
		actor auth.Principal
		want  error
	}{
		{testPrincipals()[tokenCheckerA], domain.ErrForbidden}, {seniorActor("senior"), ErrStateConflict},
	} {
		_, err = s.svc.Approve(t.Context(), step.actor, "review", app.Reference, ApproveRequest{Revision: &revision})
		requireTrue(t, "approval blocked", errors.Is(err, step.want))
		assertSeniorState(t, s, app.Reference, StateHeld, actionPartial, 0)
	}
}
