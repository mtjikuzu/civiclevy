package registration

import (
	"net/http"
	"testing"
)

const (
	claimBody       = `{"revision":1}`
	reviewQueuePath = "/api/v1/registrations/review-queue"
)

func claimedReview(t *testing.T, s *testServer) string {
	t.Helper()
	draft := createDraft(t, s, tokenMakerCheckerA, "individual", "full", individualWith("000000001", "Ada", "Lovelace"))
	assertStatus(t, submitDraft(t, s, tokenMakerCheckerA, draft.Reference, 1, ""), http.StatusOK)
	path := "/api/v1/registrations/" + draft.Reference + "/claim"
	for range 2 {
		assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, path, claimBody, "claim-once"), http.StatusOK)
	}
	return draft.Reference
}

func assertReviewClaim(t *testing.T, s *testServer, claimant string) {
	t.Helper()
	rec := s.request(t, tokenCheckerA, http.MethodGet, reviewQueuePath, "", "")
	assertStatus(t, rec, http.StatusOK)
	if rec.Header().Get("X-Submitted-Count") != "1" || rec.Header().Get("X-Held-Count") != "0" {
		t.Fatalf("queue counts %v", rec.Header())
	}
	apps := decodeQueue(t, rec)
	if len(apps) != 1 || apps[0].Claimant != claimant {
		t.Fatalf("unexpected queue %s", rec.Body)
	}
}

func TestE12mOtherCheckerCannotDecideAndClaimRemains(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ref := claimedReview(t, s)
	assertStatus(t, s.request(t, tokenCheckerFields, http.MethodPost, "/api/v1/registrations/"+ref+"/claim", claimBody, ""), http.StatusConflict)
	assertStatus(t, s.request(t, tokenCheckerFields, http.MethodPost, approvePath(ref), approveBody(t, 1), ""), http.StatusForbidden)
	assertReviewClaim(t, s, "principal-checker-a")
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(ref), approveBody(t, 1), ""), http.StatusOK)
}

func TestE12mSupervisorCannotReassignToContributingMaker(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ref := claimedReview(t, s)
	rec := s.request(t, tokenSupervisor, http.MethodPost, "/api/v1/registrations/"+ref+"/reassign", `{"revision":1,"checker":"principal-maker-checker-a","reason":"cover"}`, "")
	assertStatus(t, rec, http.StatusForbidden)
	assertReviewClaim(t, s, "principal-checker-a")
}

func TestE12mSupervisorReassignsAndReleases(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ref := claimedReview(t, s)
	base := "/api/v1/registrations/" + ref
	const assignment = `{"revision":1,"checker":"principal-checker-fields","reason":"Leave cover"}`
	for _, tc := range []struct {
		actor, path, body string
		status            int
	}{
		{tokenSupervisorB, "/release", claimBody, http.StatusNotFound},
		{tokenCheckerA, "/release", claimBody, http.StatusForbidden},
		{tokenSupervisor, "/release", `{"revision":2}`, http.StatusConflict},
		{tokenSupervisor, "/reassign", claimBody, http.StatusUnprocessableEntity},
		{tokenSupervisor, "/reassign", `{"revision":1,"checker":"principal-checker-fields","reason":" "}`, http.StatusUnprocessableEntity},
		{tokenSupervisor, "/reassign", `{"revision":1,"checker":"principal-checker-b","reason":"cover"}`, http.StatusNotFound},
		{tokenSupervisor, "/reassign", `{"revision":1,"checker":"principal-auditor-a","reason":"cover"}`, http.StatusForbidden},
		{tokenSupervisor, "/reassign", `{"revision":1,"checker":"principal-checker-a","reason":"cover"}`, http.StatusConflict},
	} {
		assertStatus(t, s.request(t, tc.actor, http.MethodPost, base+tc.path, tc.body, ""), tc.status)
	}
	assertReviewClaim(t, s, "principal-checker-a")
	rec := s.request(t, tokenSupervisor, http.MethodPost, base+"/reassign", assignment, "")
	assertStatus(t, rec, http.StatusOK)
	app := decodeApp(t, rec)
	last := app.History[len(app.History)-1]
	if last.Action != actionReassign || last.Reason != "Leave cover" || last.Metadata["previous_claimant"] != "principal-checker-a" || last.Metadata["claimant"] != "principal-checker-fields" || app.History[len(app.History)-2].Action != actionClaim {
		t.Fatalf("claim history %+v", app.History)
	}
	assertReviewClaim(t, s, "principal-checker-fields")
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, returnPath(ref), actionBody(t, 1, "Clarify"), ""), http.StatusForbidden)
	rec = s.request(t, tokenSupervisor, http.MethodPost, base+"/release", claimBody, "")
	assertStatus(t, rec, http.StatusOK)
	app = decodeApp(t, rec)
	if app.History[len(app.History)-1].Action != actionRelease {
		t.Fatal("missing release history")
	}
	assertReviewClaim(t, s, "")
	assertStatus(t, s.request(t, tokenSupervisor, http.MethodPost, base+"/release", claimBody, ""), http.StatusConflict)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, returnPath(ref), actionBody(t, 1, "Clarify"), ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, base+"/claim", claimBody, ""), http.StatusConflict)
}

func TestE12mConcurrentClaimsOnHeldWork(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	submit := func(owner string) string {
		draft := createDraft(t, s, owner, "individual", "full", individualWith("000000011", "Katherine", "Johnson"))
		assertStatus(t, submitDraft(t, s, owner, draft.Reference, 1, ""), http.StatusOK)
		return draft.Reference
	}
	submit(tokenOwner)
	ref := submit(tokenOther)
	path := "/api/v1/registrations/" + ref + "/claim"
	assertStatus(t, s.request(t, tokenCheckerB, http.MethodPost, path, claimBody, ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, path, claimBody, ""), http.StatusForbidden)
	results := make(chan int, 2)
	for _, token := range []string{tokenCheckerA, tokenCheckerFields} {
		go func() { results <- s.request(t, token, http.MethodPost, path, claimBody, "").Code }()
	}
	statuses := map[int]int{}
	for range 2 {
		statuses[<-results]++
	}
	if statuses[http.StatusOK] != 1 || statuses[http.StatusConflict] != 1 {
		t.Fatalf("claim results %v", statuses)
	}
	ownerView := s.request(t, tokenOther, http.MethodGet, "/api/v1/registrations/"+ref, "", "")
	assertStatus(t, ownerView, http.StatusOK)
	app := decodeApp(t, ownerView)
	if app.Claimant != "" || app.History[len(app.History)-1].Action == actionClaim {
		t.Fatal("applicant saw internal review assignment")
	}
	rec := s.request(t, tokenCheckerA, http.MethodGet, reviewQueuePath, "", "")
	assertStatus(t, rec, http.StatusOK)
	if rec.Header().Get("X-Submitted-Count") != "1" || rec.Header().Get("X-Held-Count") != "1" {
		t.Fatalf("queue counts %v", rec.Header())
	}
}
