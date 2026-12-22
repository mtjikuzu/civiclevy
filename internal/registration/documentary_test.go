package registration

import (
	"errors"
	"net/http"
	"strings"
	"testing"
)

const documentaryBody = `{"revision":1,"provider":"company","reason":"Checked certified extract","evidence":"sealed-extract-001","outcome":"passed"}`

func documentaryPath(ref string) string {
	return "/api/v1/registrations/" + ref + "/documentary-review"
}

func submitOfflineCompany(t *testing.T, s *testServer) string {
	t.Helper()
	s.svc.simulations[company] = simulation{fault: "unavailable"}
	draft := createDraft(t, s, tokenOwner, "organisation", purposeFull, validOrganisation())
	rec := submitDraft(t, s, tokenOwner, draft.Reference, 1, "")
	assertStatus(t, rec, http.StatusOK)
	if !hasHold(decodeApp(t, rec), "company_verification_pending") {
		t.Fatal("missing outage hold")
	}
	return draft.Reference
}

func TestOfflineCompanyWithoutEvidenceRemainsRetryableAndCannotBeApproved(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	mc := useMutableClock(t, s)
	ref := submitOfflineCompany(t, s)
	path := documentaryPath(ref)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, path, documentaryBody, ""), http.StatusForbidden)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, path, "{", ""), http.StatusBadRequest)
	for _, tc := range []struct {
		old, new string
		status   int
	}{
		{`"evidence":"sealed-extract-001",`, "", 422},
		{"sealed-extract-001", " ", 422},
		{"Checked certified extract", " ", 422},
		{"passed", "unknown", 422},
		{"company", "bank", 409},
		{"company", " ", 422},
		{`"revision":1`, `"revision":2`, 409},
	} {
		assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, path, strings.Replace(documentaryBody, tc.old, tc.new, 1), ""), tc.status)
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(ref), approveBody(t, 1), ""), http.StatusConflict)
	requireDueProcessed(t, s, mc, mc.Now().Add(testRetryDelay1), "retry", 1)
	if len(listProviderAttempts(t, s, ref, company)) != 2 || readRegistration(t, s, ref).State != StateHeld {
		t.Fatal("refusal changed retry or approval state")
	}
}

func TestDocumentaryDecisionSurvivesLateRetryWithBothOutcomesAudited(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	mc := useMutableClock(t, s)
	ref := submitOfflineCompany(t, s)
	s.svc.simulations[company] = simulation{fault: "pending"}
	requireDueProcessed(t, s, mc, mc.Now().Add(testRetryDelay1), "retry", 1)
	rec := s.request(t, tokenCheckerA, http.MethodPost, documentaryPath(ref), documentaryBody, "review-once")
	assertStatus(t, rec, http.StatusOK)
	if decodeApp(t, rec).State != StateSubmitted || strings.Contains(rec.Body.String(), "sealed-extract") {
		t.Fatal("unexpected review response")
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, documentaryPath(ref), documentaryBody, "review-once"), http.StatusOK)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, documentaryPath(ref), documentaryBody, ""), http.StatusConflict)
	_, applied, err := s.svc.DeliverCheckResult(t.Context(), servicePrincipal, "late", CheckResultDelivery{Application: ref, Revision: 1, Provider: company, Cycle: 1, Attempt: 2, Outcome: failed})
	if applied || !errors.Is(err, ErrStaleCheckResult) {
		t.Fatalf("late retry applied=%v error=%v", applied, err)
	}
	requireDueProcessed(t, s, mc, mc.Now().Add(testCheckTimeout), "expired", 0)
	for action, want := range map[string]string{"verification_documentary_review": passed, ActionCheckResultIgnored: failed} {
		if got := scalarString(t, s.store, `SELECT outcome FROM history_record WHERE target=$1 AND target_revision=1 AND purpose='company' AND action=$2`, ref, action); got != want {
			t.Errorf("%s got %s", action, got)
		}
	}
	var sealed []byte
	if err := s.store.QueryRow(t.Context(), `SELECT sealed_evidence FROM verification_review WHERE application=$1`, ref).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	plain, err := s.svc.protectedKey.Open(sealed)
	if err != nil || string(plain) != "sealed-extract-001" {
		t.Fatal("missing protected evidence")
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(ref), approveBody(t, 1), ""), http.StatusOK)
}

func TestDocumentaryReviewKeepsUnrelatedHoldAndFailedDecision(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	mc := useMutableClock(t, s)
	s.svc.simulations[bank] = simulation{fault: "timeout"}
	ref := submitOfflineCompany(t, s)
	queue, err := s.svc.ReviewQueue(t.Context(), checkerAPrincipal, "queue")
	if err != nil || len(queue) != 1 || queue[0].Reference != ref {
		t.Fatalf("offline application absent from review queue: %v", err)
	}
	path := documentaryPath(ref)
	rec := s.request(t, tokenCheckerA, http.MethodPost, path, documentaryBody, "")
	assertStatus(t, rec, http.StatusOK)
	app := decodeApp(t, rec)
	if app.State != StateHeld || len(app.Holds) != 1 || !hasHold(app, "bank_verification_pending") {
		t.Fatalf("unexpected holds %v", app.Holds)
	}
	bankBody := strings.Replace(documentaryBody, company, bank, 1)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, path, strings.Replace(bankBody, passed, failed, 1), ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, path, bankBody, ""), http.StatusConflict)
	requireDueProcessed(t, s, mc, mc.Now().Add(testRetryDelay1), "stopped", 0)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(ref), approveBody(t, 1), ""), http.StatusConflict)
}

func TestDocumentaryStorageFailurePreservesRetry(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	mc := useMutableClock(t, s)
	ref := submitOfflineCompany(t, s)
	if _, err := s.store.Exec(t.Context(), `ALTER TABLE verification_review ADD CONSTRAINT unavailable CHECK (false)`); err != nil {
		t.Fatal(err)
	}
	rec := s.request(t, tokenCheckerA, http.MethodPost, documentaryPath(ref), documentaryBody, "")
	assertStatus(t, rec, http.StatusInternalServerError)
	requireDueProcessed(t, s, mc, mc.Now().Add(testRetryDelay1), "still-due", 1)
}
