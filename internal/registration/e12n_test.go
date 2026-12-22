package registration

import (
	"net/http"
	"testing"
	"time"
)

const overduePath = "/api/v1/registrations/overdue-reviews"

func submitForDeadline(t *testing.T, s *testServer) string {
	t.Helper()
	draft := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000001", "Ada", "Lovelace"))
	uploadProof(t, s, tokenOwner, draft.Reference, 1, "PROOF12345", samplePDF)
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
	return draft.Reference
}

func runDeadlineJob(t *testing.T, s *testServer, mc *mutableClock, at time.Time) {
	t.Helper()
	mc.Set(at)
	if _, err := s.svc.RunScheduledDaily(t.Context(), "deadline-job"); err != nil {
		t.Fatal(err)
	}
}

func checkEscalations(t *testing.T, s *testServer, ref, action string, want int64) {
	t.Helper()
	got := scalarInt(t, s.store, `SELECT count(*) FROM domain_events_outbox WHERE data->>'action'='task_escalated'
 AND data->>'destination'='supervisor' AND data->>'office'='A' AND data->>'case_reference'=$1 AND data->>'task_action'=$2`, ref, action)
	if got != want {
		t.Fatalf("%s escalations = %d, want %d", action, got, want)
	}
}

func TestE12nDailyRetriesEscalateOnceAndScopeOverdueReviews(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	mc := useMutableClock(t, s)
	ref := claimedReview(t, s)
	for _, days := range []int{10, 11} {
		runDeadlineJob(t, s, mc, fixedInstant.AddDate(0, 0, days))
	}
	checkEscalations(t, s, ref, "registration_review", 1)
	assertReviewClaim(t, s, "principal-checker-a")
	rec := s.request(t, tokenSupervisor, http.MethodGet, overduePath, "", "")
	assertStatus(t, rec, http.StatusOK)
	if apps := decodeQueue(t, rec); len(apps) != 1 || apps[0].Reference != ref || apps[0].State != StateSubmitted {
		t.Fatalf("overdue reviews = %+v", apps)
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodGet, overduePath, "", ""), http.StatusForbidden)
	assertNoOverdue(t, s, tokenSupervisorB)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, returnPath(ref), actionBody(t, 1, "clarify evidence"), ""), http.StatusOK)
	assertNoOverdue(t, s, tokenSupervisor)
	runDeadlineJob(t, s, mc, fixedInstant.AddDate(0, 0, 30))
	checkEscalations(t, s, ref, "registration_correction", 1)
}

func assertNoOverdue(t *testing.T, s *testServer, token string) {
	t.Helper()
	rec := s.request(t, token, http.MethodGet, overduePath, "", "")
	assertStatus(t, rec, http.StatusOK)
	if len(decodeQueue(t, rec)) != 0 {
		t.Fatal("unexpected overdue review")
	}
}

func TestE12nFridaySubmissionSkipsWeekendAndHolidayMonday(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	mc := useMutableClock(t, s)
	friday := fixedInstant.AddDate(0, 0, 3)
	mc.Set(friday)
	s.pack.Processing.Deadlines.Holidays = []string{"2026-12-21"}
	ref := submitForDeadline(t, s)
	due := friday.AddDate(0, 0, 10)
	runDeadlineJob(t, s, mc, due)
	checkEscalations(t, s, ref, "registration_review", 0)
	runDeadlineJob(t, s, mc, due.Add(time.Second))
	checkEscalations(t, s, ref, "registration_review", 1)
	if got := scalarString(t, s.store, `SELECT data->>'task_deadline' FROM domain_events_outbox WHERE data->>'case_reference'=$1 AND data->>'task_action'='registration_review'`, ref); got != due.Format(time.RFC3339) {
		t.Fatalf("deadline = %s, want %s", got, due)
	}
}

func TestE12nThreeDaysOfLegalAdvicePauseReviewOnly(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	mc := useMutableClock(t, s)
	ref := submitForDeadline(t, s)
	e12dAssertSupervisorReferralHeld(t, s, ref)
	legal := scalarString(t, s.store, `SELECT reference FROM legal_referral WHERE application=$1`, ref)
	s.pack.Processing.Deadlines.LegalOpinion = 2
	runDeadlineJob(t, s, mc, fixedInstant.AddDate(0, 0, 3))
	checkEscalations(t, s, ref, "registration_legal_opinion", 1)
	assertNoOverdue(t, s, tokenSupervisor)
	e12dRecordLegalOpinion(t, s, legal)
	due := fixedInstant.AddDate(0, 0, 10)
	runDeadlineJob(t, s, mc, due)
	checkEscalations(t, s, ref, "registration_review", 0)
	runDeadlineJob(t, s, mc, due.Add(time.Second))
	checkEscalations(t, s, ref, "registration_review", 1)
}

func TestE12nEscalatesToDistrictSupervisor(t *testing.T) {
	t.Parallel()
	s := districtServer(t)
	mc := useMutableClock(t, s)
	profile := validIndividual()
	profile["addresses"].([]any)[0].(map[string]any)["district_code"] = "D2"
	draft := createDraft(t, s, tokenOwner, "individual", "full", profile)
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
	runDeadlineJob(t, s, mc, fixedInstant.AddDate(0, 0, 10))
	assertNoOverdue(t, s, tokenSupervisor)
	rec := s.request(t, tokenSupervisorB, http.MethodGet, overduePath, "", "")
	assertStatus(t, rec, http.StatusOK)
	if rec.Header().Get("X-Submitted-Count") != "1" || rec.Header().Get("X-Held-Count") != "0" {
		t.Fatalf("district overdue counts %v", rec.Header())
	}
	if apps := decodeQueue(t, rec); len(apps) != 1 || apps[0].Reference != draft.Reference {
		t.Fatalf("district overdue reviews = %+v", apps)
	}
	if office := scalarString(t, s.store, `SELECT data->>'office' FROM domain_events_outbox WHERE data->>'case_reference'=$1 AND data->>'task_action'='registration_review'`, draft.Reference); office != "B" {
		t.Fatalf("escalation office = %q", office)
	}
}
