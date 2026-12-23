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

// requireClaimRows checks the stored claimant and the claim-related history
// rows for one application.
func requireClaimRows(t *testing.T, s *testServer, ref, claimant string, claims, reassigns, releases int64) {
	t.Helper()
	requireRows(t, s, "stored claimant", 1, `SELECT count(*) FROM party_application WHERE reference=$1 AND claimant=$2`, ref, claimant)
	for action, want := range map[string]int64{actionClaim: claims, actionReassign: reassigns, actionRelease: releases} {
		requireRows(t, s, action+" history rows", want, `SELECT count(*) FROM history_record WHERE target=$1 AND action=$2`, ref, action)
	}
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
	// The replayed first claim wrote one history row. The rival claim and the
	// refused decision changed nothing and the claim still stands.
	requireClaimRows(t, s, ref, "principal-checker-a", 1, 0, 0)
	requireRows(t, s, "history rows by the rival checker", 0, `SELECT count(*) FROM history_record WHERE target=$1 AND actor='principal-checker-fields' AND outcome='success'`, ref)
	requireRows(t, s, "approval history", 0, `SELECT count(*) FROM history_record WHERE target=$1 AND action='application_approved'`, ref)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(ref), approveBody(t, 1), ""), http.StatusOK)
	requireRows(t, s, "claimant approval history", 1, `SELECT count(*) FROM history_record WHERE target=$1 AND action='application_approved' AND actor='principal-checker-a'`, ref)
}

func TestE12mSupervisorCannotReassignToContributingMaker(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ref := claimedReview(t, s)
	rec := s.request(t, tokenSupervisor, http.MethodPost, "/api/v1/registrations/"+ref+"/reassign", `{"revision":1,"checker":"principal-maker-checker-a","reason":"cover"}`, "")
	assertStatus(t, rec, http.StatusForbidden)
	assertReviewClaim(t, s, "principal-checker-a")
	requireClaimRows(t, s, ref, "principal-checker-a", 1, 0, 0)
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
	requireClaimRows(t, s, ref, "principal-checker-a", 1, 0, 0)
	rec := s.request(t, tokenSupervisor, http.MethodPost, base+"/reassign", assignment, "")
	assertStatus(t, rec, http.StatusOK)
	app := decodeApp(t, rec)
	last := app.History[len(app.History)-1]
	if last.Action != actionReassign || last.Reason != "Leave cover" || last.Metadata["previous_claimant"] != "principal-checker-a" || last.Metadata["claimant"] != "principal-checker-fields" || app.History[len(app.History)-2].Action != actionClaim {
		t.Fatalf("claim history %+v", app.History)
	}
	assertReviewClaim(t, s, "principal-checker-fields")
	requireClaimRows(t, s, ref, "principal-checker-fields", 1, 1, 0)
	requireRows(t, s, "reassignment history", 1, `SELECT count(*) FROM history_record WHERE target=$1 AND action=$2 AND actor='principal-supervisor-a' AND reason='Leave cover'`, ref, actionReassign)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, returnPath(ref), actionBody(t, 1, "Clarify"), ""), http.StatusForbidden)
	rec = s.request(t, tokenSupervisor, http.MethodPost, base+"/release", claimBody, "")
	assertStatus(t, rec, http.StatusOK)
	app = decodeApp(t, rec)
	if app.History[len(app.History)-1].Action != actionRelease {
		t.Fatal("missing release history")
	}
	assertReviewClaim(t, s, "")
	requireClaimRows(t, s, ref, "", 1, 1, 1)
	assertStatus(t, s.request(t, tokenSupervisor, http.MethodPost, base+"/release", claimBody, ""), http.StatusConflict)
	requireClaimRows(t, s, ref, "", 1, 1, 1)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, returnPath(ref), actionBody(t, 1, "Clarify"), ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, base+"/claim", claimBody, ""), http.StatusConflict)
	requireRows(t, s, "return history", 1, `SELECT count(*) FROM history_record WHERE target=$1 AND action='application_returned' AND reason='Clarify'`, ref)
	requireClaimRows(t, s, ref, "", 1, 1, 1)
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
	// Exactly one racing claim won: one stored claimant and one history row.
	requireRows(t, s, "claim history rows", 1, `SELECT count(*) FROM history_record WHERE target=$1 AND action=$2`, ref, actionClaim)
	requireRows(t, s, "stored claimants", 1, `SELECT count(*) FROM party_application WHERE reference=$1 AND claimant IN ('principal-checker-a','principal-checker-fields')`, ref)
	requireRows(t, s, "claimed applications", 1, `SELECT count(*) FROM party_application WHERE claimant<>''`)
}
