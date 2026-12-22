package registration

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const legalDigest = "18e80bb016308c597d52a37c1173fc4a3c1393aeac9c33ea7f0cdada5221c3c8"

func withdrawalURL(r LegalReferral) string {
	return "/api/v1/legal-referrals/" + r.Reference + "/withdraw"
}

func TestE13fMissingAttachmentKeepsClockPausedAndApprovalBlocked(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ref := completeSubmittedIndividual(t, s)
	r := openReferralFor(t, s, ref, "Residency?")
	for _, body := range []string{
		`{"opinion":"yes"}`,
		`{"opinion":"yes","evidence_references":["PROOF12345"]}`,
		`{"opinion":"yes","evidence_references":["PROOF12345"],"attachment_digests":{"PROOF12345":"bad"}}`,
	} {
		assertStatus(t, s.request(t, tokenLegalOfficer, http.MethodPost, legalOpinionPath(r.Reference), body, ""), http.StatusUnprocessableEntity)
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(ref), approveBody(t, 1), ""), http.StatusConflict)
	if got := scalarString(t, s.store, `SELECT state FROM application_processing_clock WHERE application=$1`, ref); got != ProcessingStatePaused {
		t.Fatal(got)
	}
}

func TestE13fWithdrawalClearsQueueAndStopsHoldTime(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	mc := useMutableClock(t, s)
	ref := completeSubmittedIndividual(t, s)
	r := openReferralFor(t, s, ref, "Residency?")
	mc.Set(fixedInstant.Add(time.Hour))
	for _, tc := range []struct {
		revision int
		reason   string
		code     int
	}{{1, " ", 422}, {2, "obsolete", 409}, {1, "obsolete", 200}, {1, "again", 409}} {
		assertStatus(t, s.request(t, tokenSupervisor, http.MethodPost, withdrawalURL(r), actionBody(t, tc.revision, tc.reason), ""), tc.code)
	}
	mc.Set(fixedInstant.Add(3 * time.Hour))
	app := decodeApp(t, s.request(t, tokenSupervisor, http.MethodGet, "/api/v1/registrations/"+ref, "", ""))
	if app.State != StateSubmitted || len(app.Holds) != 0 || app.ProcessingClock.ActiveHours != 2 || app.ProcessingClock.OnHoldHours != 1 {
		t.Fatalf("withdrawal: %+v", app)
	}
	if scalarInt(t, s.store, `SELECT count(*) FROM history_record WHERE target=$1 AND action='legal_referral_withdrawn' AND reason='obsolete'`, ref) != 1 {
		t.Fatal("missing withdrawal history")
	}
	rec := s.request(t, tokenLegalOfficer, http.MethodGet, "/api/v1/legal-referrals/review-queue", "", "")
	assertStatus(t, rec, 200)
	if len(decodeLegalQueue(t, rec.Body.Bytes())) != 0 {
		t.Fatal("withdrawn referral in queue")
	}
}

func TestE13fCompletedDossierRetainsOpinionClockAndRejectsWithdrawal(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	mc := useMutableClock(t, s)
	ref := submitForDeadline(t, s)
	mc.Set(fixedInstant.Add(2 * time.Hour))
	r := openReferralFor(t, s, ref, "Residency?")
	mc.Set(fixedInstant.Add(5 * time.Hour))
	mismatch := mustJSON(t, map[string]any{"opinion": "yes", "evidence_references": []string{"PROOF12345"}, "attachment_digests": map[string]string{"PROOF12345": strings.Repeat("0", 64)}})
	assertStatus(t, s.request(t, tokenLegalOfficer, http.MethodPost, legalOpinionPath(r.Reference), mismatch, ""), 422)
	answered := e12dRecordLegalOpinion(t, s, r.Reference)
	assertStatus(t, s.request(t, tokenSupervisor, http.MethodPost, withdrawalURL(r), actionBody(t, 1, "obsolete"), ""), 409)
	e12dAssertOpinionAuditAndSupervisorNotification(t, s, ref, answered)
	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(ref), approveBody(t, 1), "")
	assertStatus(t, rec, 200)
	mc.Set(fixedInstant.Add(10 * time.Hour))
	view := decodeView(t, s.request(t, tokenAuditorA, http.MethodGet, "/api/v1/taxpayers/"+decodeApp(t, rec).Taxpayer.TIN, "", ""))
	if len(view.LegalReferrals) != 1 {
		t.Fatal(view.LegalReferrals)
	}
	got := view.LegalReferrals[0]
	if got.Question != r.Question || got.Opinion != answered.Opinion || got.AnsweredBy != answered.AnsweredBy || got.AttachmentDigests["PROOF12345"] != legalDigest {
		t.Fatal(got)
	}
	c := got.ProcessingClock
	if c == nil || c.State != ProcessingStateStopped || c.ActiveHours != 2 || c.OnHoldHours != 3 || c.DigitalVATRemainingSeconds != int64(s.svc.pack.Processing.DigitalVatDeadlineHours-2)*3600 {
		t.Fatal(c)
	}
	for _, query := range []string{`UPDATE legal_referral SET opinion='changed' WHERE reference=$1`, `DELETE FROM legal_referral WHERE reference=$1`} {
		if _, err := s.store.Exec(t.Context(), query, r.Reference); err == nil {
			t.Fatal("mutable evidence")
		}
	}
}

func TestE13fListedAmendmentStaysHeldUntilRevisionHasOpinion(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approveIndividual(t, s)
	e2mForceReview(s)
	s.svc.pack.LegalReferralFields = []string{"/profile/addresses"}
	ref := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"), "2 New Road")).Reference
	uploadProof(t, s, tokenOwner, ref, 1, "PROOF12345", samplePDF)
	assertStatus(t, submitDraft(t, s, tokenOwner, ref, 1, ""), 200)
	checkBlocked := func() {
		t.Helper()
		assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(ref), reviewApproveBody(t, 1), ""), 409)
		if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference=$1`, ref); got != StateHeld {
			t.Fatal(got)
		}
	}
	checkBlocked()
	r := openReferralFor(t, s, ref, "Residency?")
	assertStatus(t, s.request(t, tokenSupervisor, http.MethodPost, withdrawalURL(r), actionBody(t, 1, "obsolete"), ""), 200)
	checkBlocked()
	r = openReferralFor(t, s, ref, "Which district?")
	e12dRecordLegalOpinion(t, s, r.Reference)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(ref), reviewApproveBody(t, 1), ""), 200)
}

func TestE13fOnlyReferrerCanWithdrawAndApplicantPauseSurvives(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ref := completeSubmittedIndividual(t, s)
	r := openReferralFor(t, s, ref, "Residency?")
	other := supervisorA()
	other.ID = "another-supervisor"
	rev := 1
	if _, err := s.svc.WithdrawLegalReferral(t.Context(), other, "other", r.Reference, ReasonRequest{Revision: &rev, Reason: ptrString("obsolete")}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatal(err)
	}
	for token, code := range map[string]int{tokenCheckerA: 403, tokenSupervisorB: 404} {
		assertStatus(t, s.request(t, token, http.MethodPost, withdrawalURL(r), actionBody(t, 1, "obsolete"), ""), code)
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, returnPath(ref), actionBody(t, 1, "provide proof"), ""), 200)
	rec := s.request(t, tokenSupervisor, http.MethodPost, withdrawalURL(r), actionBody(t, 1, "obsolete"), "")
	assertStatus(t, rec, 200)
	app := decodeApp(t, rec)
	if app.State != StateReturned || app.ProcessingClock.State != ProcessingStatePaused || !containsHold(app.ProcessingClock.HoldReasons, holdApplicantEvidence) {
		t.Fatal(app.ProcessingClock)
	}
}

func TestE13fEarlierOpinionDoesNotAuthorizeResubmittedAmendment(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approveIndividual(t, s)
	e2mForceReview(s)
	s.svc.pack.LegalReferralFields = []string{"/profile/addresses"}
	proposal := withAddress(individualWith("000000001", "Ada", "Lovelace"), "2 New Road")
	ref := createAmendment(t, s, proposal).Reference
	uploadProof(t, s, tokenOwner, ref, 1, "PROOF12345", samplePDF)
	assertStatus(t, submitDraft(t, s, tokenOwner, ref, 1, ""), 200)
	r := openReferralFor(t, s, ref, "Which district?")
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, returnPath(ref), actionBody(t, 1, "provide proof"), ""), 200)
	answer := e12dRecordLegalOpinion(t, s, r.Reference)
	if answer.ProcessingClock.State != ProcessingStatePaused {
		t.Fatal(answer)
	}
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, revisePath(ref), mustJSON(t, map[string]any{"revision": 1, "profile": withAddress(proposal, "3 New Road")}), ""), 200)
	assertStatus(t, submitDraft(t, s, tokenOwner, ref, 2, ""), 200)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(ref), reviewApproveBody(t, 2), ""), 409)
	app := decodeApp(t, s.request(t, tokenSupervisor, http.MethodGet, "/api/v1/registrations/"+ref, "", ""))
	if app.State != StateHeld || len(app.LegalReferrals) != 1 || app.LegalReferrals[0].ApplicationRevision != 1 || app.LegalReferrals[0].AttachmentDigests["PROOF12345"] != legalDigest {
		t.Fatal(app.LegalReferrals)
	}
}
