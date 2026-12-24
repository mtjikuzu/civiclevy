package registration

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func e2aAdvanceRevisionToFour(t *testing.T, s *testServer) {
	t.Helper()
	e2mForceReview(s)
	for revision := 2; revision <= 4; revision++ {
		profile := withAddress(individualWith("000000001", "Ada", "Lovelace"),
			fmt.Sprintf("%d Advance Road", revision))
		amendment := createAmendment(t, s, profile)
		if amendment.PriorPartyRevision != revision-1 {
			t.Fatalf("advance amendment prior revision = %d, want %d", amendment.PriorPartyRevision, revision-1)
		}
		assertStatus(t, submitDraft(t, s, tokenOwner, amendment.Reference, 1, ""), http.StatusOK)
		assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
			approvePath(amendment.Reference), reviewApproveBody(t, 1), ""), http.StatusOK)
	}
}

func e2aSend(ctx context.Context, handler http.Handler, token, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
	if token != "" {
		req.Header.Set(auth.SyntheticPrincipalHeader, token)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func e2aOpenAmendmentCount(t *testing.T, s *testServer, partyRef string) int64 {
	t.Helper()
	return scalarInt(t, s.store,
		`SELECT count(*) FROM party_application
		 WHERE purpose = 'profile_amendment' AND party_ref = $1
		   AND state IN ('submitted', 'held')`, partyRef)
}

func e2aAssertOpenRequestConflict(t *testing.T, rec *httptest.ResponseRecorder, openReference string) {
	t.Helper()
	assertStatus(t, rec, http.StatusConflict)
	problem := decodeProblem(t, rec)
	if problem.Status != http.StatusConflict || problem.Detail != "conflict" {
		t.Fatalf("open request problem = %+v", problem)
	}
	found := false
	for _, issue := range problem.Errors {
		if issue.Pointer == pointerOpenMaintenanceRequest &&
			issue.Reason == maintenanceRequestOpenReason &&
			strings.Contains(issue.Detail, openReference) {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("open request conflict %+v did not identify %q", problem, openReference)
	}
	if !strings.Contains(rec.Body.String(), openReference) {
		t.Fatalf("open request conflict body %q did not contain %q", rec.Body.String(), openReference)
	}
}

func TestE2aConcurrentAmendmentSubmissionReservesOneOpenRequest(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	e2aAdvanceRevisionToFour(t, s)
	for round := 0; round < 5; round++ {
		runE2aConcurrentRound(t, s, approved.Party, round)
	}
}

func runE2aConcurrentRound(t *testing.T, s *testServer, partyRef string, round int) {
	t.Helper()
	first := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"),
		fmt.Sprintf("%d Winner Road", round+2)))
	second := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"),
		fmt.Sprintf("%d Contender Road", round+2)))
	if first.PriorPartyRevision != 4 || second.PriorPartyRevision != 4 {
		t.Fatalf("round %d competing bases = %d/%d, want 4/4",
			round, first.PriorPartyRevision, second.PriorPartyRevision)
	}
	refs := []string{first.Reference, second.Reference}
	results := e2aRaceSubmissions(t, s, refs, []string{tokenOwner, tokenOwner})
	winner, loser, winnerRef, loserRef := selectE2aWinner(t, round, refs, results)
	if app := decodeApp(t, winner); app.Reference != winnerRef || app.State != StateSubmitted {
		t.Fatalf("round %d winning application = %+v", round, app)
	}
	e2aAssertOpenRequestConflict(t, loser, winnerRef)
	assertE2aOpenCount(t, s, partyRef, 1, round, "after submission")
	assertE2aLostSubmission(t, s, loserRef, round)
	withdrawRec := s.request(t, tokenOwner, http.MethodPost, withdrawPath(winnerRef),
		actionBody(t, 1, "round complete"), "")
	assertStatus(t, withdrawRec, http.StatusOK)
	assertE2aOpenCount(t, s, partyRef, 0, round, "after release")
}

func e2aRaceSubmissions(t *testing.T, s *testServer, refs, tokens []string) []*httptest.ResponseRecorder {
	t.Helper()
	ctx := t.Context()
	results := make([]*httptest.ResponseRecorder, len(refs))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for index := range refs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			results[i] = e2aSend(ctx, s.handler, tokens[i], http.MethodPost,
				submitPath(refs[i]), `{"revision":1}`)
		}(index)
	}
	close(start)
	wg.Wait()
	return results
}

func selectE2aWinner(t *testing.T, round int, refs []string,
	results []*httptest.ResponseRecorder) (winner, loser *httptest.ResponseRecorder, winnerRef, loserRef string) {
	t.Helper()
	switch {
	case results[0].Code == http.StatusOK && results[1].Code == http.StatusConflict:
		return results[0], results[1], refs[0], refs[1]
	case results[1].Code == http.StatusOK && results[0].Code == http.StatusConflict:
		return results[1], results[0], refs[1], refs[0]
	default:
		t.Fatalf("round %d statuses = %d/%d, want one 200 and one 409; bodies=%s | %s",
			round, results[0].Code, results[1].Code, results[0].Body.String(), results[1].Body.String())
		return nil, nil, "", ""
	}
}

func assertE2aOpenCount(t *testing.T, s *testServer, partyRef string, want int64, round int, label string) {
	t.Helper()
	if got := e2aOpenAmendmentCount(t, s, partyRef); got != want {
		t.Fatalf("round %d open amendment rows %s = %d, want %d", round, label, got, want)
	}
}

func assertE2aLostSubmission(t *testing.T, s *testServer, loserRef string, round int) {
	t.Helper()
	if got := scalarString(t, s.store,
		`SELECT state FROM party_application WHERE reference = $1`, loserRef); got != StateDraft {
		t.Fatalf("round %d losing application state = %q, want draft", round, got)
	}
	if scalarInt(t, s.store,
		`SELECT count(*) FROM party_application WHERE reference = $1 AND submitted_at IS NULL`, loserRef) != 1 {
		t.Fatalf("round %d losing application retained a submission timestamp", round)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'application_submitted'`, loserRef); got != 0 {
		t.Fatalf("round %d losing application submission history rows = %d, want 0", round, got)
	}
}

func TestE2aReservationRelease(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"approve", "reject", "withdraw"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			runE2aReservationRelease(t, action)
		})
	}
}

func runE2aReservationRelease(t *testing.T, action string) {
	t.Helper()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	e2mForceReview(s)
	open := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"), "2 Open Road"))
	assertStatus(t, submitDraft(t, s, tokenOwner, open.Reference, 1, ""), http.StatusOK)
	blocked := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"), "3 Blocked Road"))
	e2aAssertOpenRequestConflict(t, submitDraft(t, s, tokenOwner, blocked.Reference, 1, ""), open.Reference)
	if got := scalarString(t, s.store,
		`SELECT state FROM party_application WHERE reference = $1`, blocked.Reference); got != StateDraft {
		t.Fatalf("blocked draft state = %q, want draft", got)
	}
	switch action {
	case "approve":
		runE2aReleaseApprove(t, s, open.Reference)
	case "reject":
		runE2aReleaseReject(t, s, open.Reference, blocked.Reference)
	case "withdraw":
		runE2aReleaseWithdraw(t, s, open.Reference, blocked.Reference)
	}
	if got := e2aOpenAmendmentCount(t, s, approved.Party); got != 1 {
		t.Fatalf("open amendment rows after %s = %d, want 1", action, got)
	}
}

func runE2aReleaseApprove(t *testing.T, s *testServer, reference string) {
	t.Helper()
	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(reference), reviewApproveBody(t, 1), "")
	assertStatus(t, rec, http.StatusOK)
	if app := decodeApp(t, rec); app.State != StateCompleted {
		t.Fatalf("approved amendment = %+v", app)
	}
	next := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"), "4 After Approve Road"))
	if next.PriorPartyRevision != 2 {
		t.Fatalf("next amendment prior revision = %d, want 2", next.PriorPartyRevision)
	}
	assertStatus(t, submitDraft(t, s, tokenOwner, next.Reference, 1, ""), http.StatusOK)
}

func runE2aReleaseReject(t *testing.T, s *testServer, reference, blockedRef string) {
	t.Helper()
	rec := s.request(t, tokenCheckerA, http.MethodPost, rejectPath(reference),
		actionBody(t, 1, "not accepted"), "")
	assertStatus(t, rec, http.StatusOK)
	if app := decodeApp(t, rec); app.State != StateRejected {
		t.Fatalf("rejected amendment = %+v", app)
	}
	assertStatus(t, submitDraft(t, s, tokenOwner, blockedRef, 1, ""), http.StatusOK)
}

func runE2aReleaseWithdraw(t *testing.T, s *testServer, reference, blockedRef string) {
	t.Helper()
	rec := s.request(t, tokenOwner, http.MethodPost, withdrawPath(reference),
		actionBody(t, 1, "no longer needed"), "")
	assertStatus(t, rec, http.StatusOK)
	if app := decodeApp(t, rec); app.State != StateCancelled {
		t.Fatalf("withdrawn amendment = %+v", app)
	}
	assertStatus(t, submitDraft(t, s, tokenOwner, blockedRef, 1, ""), http.StatusOK)
}

func TestE2aReservationRollback(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		action string
	}{
		{name: "approve", action: ActionApproved},
		{name: "reject", action: ActionRejected},
		{name: "withdraw", action: ActionWithdrawn},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			approved := approveIndividual(t, s)
			e2mForceReview(s)
			open := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"), "2 Rollback Road"))
			assertStatus(t, submitDraft(t, s, tokenOwner, open.Reference, 1, ""), http.StatusOK)
			blocked := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"), "3 Still Blocked Road"))

			installTriggerFailure(t, s.store, "fail_e2a_close", tc.action)
			var rec *httptest.ResponseRecorder
			switch tc.name {
			case "approve":
				rec = s.request(t, tokenCheckerA, http.MethodPost, approvePath(open.Reference), reviewApproveBody(t, 1), "")
			case "reject":
				rec = s.request(t, tokenCheckerA, http.MethodPost, rejectPath(open.Reference),
					actionBody(t, 1, "rollback reject"), "")
			case "withdraw":
				rec = s.request(t, tokenOwner, http.MethodPost, withdrawPath(open.Reference),
					actionBody(t, 1, "rollback withdraw"), "")
			}
			assertStatus(t, rec, http.StatusInternalServerError)
			if got := scalarString(t, s.store,
				`SELECT state FROM party_application WHERE reference = $1`, open.Reference); got != StateSubmitted {
				t.Fatalf("state after rolled back %s = %q, want submitted", tc.name, got)
			}
			if got := scalarInt(t, s.store,
				`SELECT revision FROM party WHERE reference = $1`, approved.Party); got != 1 {
				t.Fatalf("party revision after rolled back %s = %d, want 1", tc.name, got)
			}
			if got := e2aOpenAmendmentCount(t, s, approved.Party); got != 1 {
				t.Fatalf("open amendment rows after rolled back %s = %d, want 1", tc.name, got)
			}
			e2aAssertOpenRequestConflict(t, submitDraft(t, s, tokenOwner, blocked.Reference, 1, ""), open.Reference)
		})
	}
}

func TestE2aStaleBaseRevisionRejectedWithoutReservation(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	e2mForceReview(s)

	stale := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"), "2 Stale Road"))
	if stale.PriorPartyRevision != 1 {
		t.Fatalf("stale amendment prior revision = %d, want 1", stale.PriorPartyRevision)
	}
	current := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"), "2 Current Road"))
	assertStatus(t, submitDraft(t, s, tokenOwner, current.Reference, 1, ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		approvePath(current.Reference), reviewApproveBody(t, 1), ""), http.StatusOK)
	if got := scalarInt(t, s.store, `SELECT revision FROM party WHERE reference = $1`, approved.Party); got != 2 {
		t.Fatalf("party revision after current amendment = %d, want 2", got)
	}

	staleRec := submitDraft(t, s, tokenOwner, stale.Reference, 1, "")
	assertStatus(t, staleRec, http.StatusConflict)
	if problem := decodeProblem(t, staleRec); problem.Detail != "conflict" ||
		len(problem.Errors) != 1 || problem.Errors[0].Pointer != "/prior_party_revision" ||
		problem.Errors[0].Reason != string(domain.ReasonProfileSuperseded) {
		t.Fatalf("stale base revision problem = %+v", problem)
	}
	if got := scalarString(t, s.store,
		`SELECT state FROM party_application WHERE reference = $1`, stale.Reference); got != StateDraft {
		t.Fatalf("stale draft state = %q, want draft", got)
	}
	if scalarInt(t, s.store,
		`SELECT count(*) FROM party_application WHERE reference = $1 AND submitted_at IS NULL`, stale.Reference) != 1 {
		t.Fatalf("stale draft retained a submission timestamp")
	}
	if got := e2aOpenAmendmentCount(t, s, approved.Party); got != 0 {
		t.Fatalf("open amendment rows after stale submit = %d, want 0", got)
	}

	next := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"), "3 After Stale Road"))
	if next.PriorPartyRevision != 2 {
		t.Fatalf("next amendment prior revision = %d, want 2", next.PriorPartyRevision)
	}
	assertStatus(t, submitDraft(t, s, tokenOwner, next.Reference, 1, ""), http.StatusOK)
}

func TestE2aCompetingDraftsAllowedUntilSubmission(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	e2mForceReview(s)

	refs := make([]string, 0, 3)
	for index := 0; index < 3; index++ {
		draft := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"),
			fmt.Sprintf("%d Draft Road", index+2)))
		if draft.PriorPartyRevision != 1 || draft.State != StateDraft {
			t.Fatalf("draft %d = %+v", index, draft)
		}
		refs = append(refs, draft.Reference)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM party_application
		 WHERE purpose = 'profile_amendment' AND party_ref = $1 AND state = 'draft'`, approved.Party); got != 3 {
		t.Fatalf("stored amendment drafts = %d, want 3", got)
	}
	if got := e2aOpenAmendmentCount(t, s, approved.Party); got != 0 {
		t.Fatalf("open amendment rows before submission = %d, want 0", got)
	}

	assertStatus(t, submitDraft(t, s, tokenOwner, refs[0], 1, ""), http.StatusOK)
	if got := e2aOpenAmendmentCount(t, s, approved.Party); got != 1 {
		t.Fatalf("open amendment rows after one submission = %d, want 1", got)
	}
	for _, ref := range refs[1:] {
		e2aAssertOpenRequestConflict(t, submitDraft(t, s, tokenOwner, ref, 1, ""), refs[0])
	}
}

func TestE2aReservationAuth(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	e2mForceReview(s)
	open := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"), "2 Open Road"))
	assertStatus(t, submitDraft(t, s, tokenOwner, open.Reference, 1, ""), http.StatusOK)
	draft := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"), "3 Private Road"))

	for _, tc := range []struct {
		name  string
		token string
		want  int
	}{
		{name: "other applicant", token: tokenOther, want: http.StatusNotFound},
		{name: "wrong office maker", token: tokenMakerB, want: http.StatusNotFound},
		{name: "checker", token: tokenCheckerA, want: http.StatusForbidden},
		{name: "auditor", token: tokenAuditorA, want: http.StatusForbidden},
		{name: "unauthenticated", token: "", want: http.StatusUnauthorized},
	} {
		rec := s.request(t, tc.token, http.MethodPost, submitPath(draft.Reference), `{"revision":1}`, "")
		assertStatus(t, rec, tc.want)
		body := rec.Body.String()
		if strings.Contains(body, open.Reference) || strings.Contains(body, maintenanceRequestOpenReason) {
			t.Fatalf("%s submit disclosed open request: %s", tc.name, body)
		}
	}
	if got := scalarString(t, s.store,
		`SELECT state FROM party_application WHERE reference = $1`, draft.Reference); got != StateDraft {
		t.Fatalf("unauthorised submit changed draft state = %q, want draft", got)
	}
	if got := e2aOpenAmendmentCount(t, s, approved.Party); got != 1 {
		t.Fatalf("open amendment rows after unauthorised submits = %d, want 1", got)
	}
}
