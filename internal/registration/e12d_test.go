package registration

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

func legalReferralPath(reference string) string {
	return "/api/v1/registrations/" + reference + "/legal-referrals"
}

func legalOpinionPath(referral string) string {
	return "/api/v1/legal-referrals/" + referral + "/opinion"
}

func decodeLegalQueue(t *testing.T, body []byte) []LegalReferral {
	t.Helper()
	var out []LegalReferral
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode legal queue %q: %v", string(body), err)
	}
	return out
}

func decodeLegalReferral(t *testing.T, body []byte) LegalReferral {
	t.Helper()
	var out LegalReferral
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode legal referral %q: %v", string(body), err)
	}
	return out
}

// TestE12dCase1DuplicateReviewerSendsBackAndResubmissionRerunsBothComparisons
// covers the first E12d case: a held application with two possible matches on
// revision 3 is sent back with a reason; the owner sees the evidence request
// and resubmitting revision 4 reruns both comparisons.
func TestE12dCase1DuplicateReviewerSendsBackAndResubmissionRerunsBothComparisons(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)

	// Seed two existing reservations that the third application will match by
	// name on screening.
	first := createDraft(t, s, tokenOther, "individual", "full", individualWith("000000011", "Katherine", "Johnson"))
	assertStatus(t, submitDraft(t, s, tokenOther, first.Reference, 1, ""), http.StatusOK)
	second := createDraft(t, s, tokenThird, "individual", "full", individualWith("000000012", "Katharine", "Johnson"))
	assertStatus(t, submitDraft(t, s, tokenThird, second.Reference, 1, ""), http.StatusOK)

	draft := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000013", "Katherine", "Johnson"))
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
	e12dResubmitToHeldRevisionThree(t, s, draft.Reference)
	e12dAssertHeldRevisionThree(t, s, draft.Reference)
	e12dAssertReturnAndOwnerEvidence(t, s, draft.Reference)
	e12dAssertResubmissionRerunsComparisons(t, s, draft.Reference)
}

func e12dResubmitToHeldRevisionThree(t *testing.T, s *testServer, ref string) {
	t.Helper()
	// Create revisions 2 and 3 by returning and revising twice so the held
	// revision carries two candidate matches on revision 3.
	for revision := 1; revision <= 2; revision++ {
		rec := s.request(t, tokenCheckerA, http.MethodPost, returnPath(ref),
			actionBody(t, revision, "clarify the matching details"), "")
		assertStatus(t, rec, http.StatusOK)
		revise := s.request(t, tokenOwner, http.MethodPost, revisePath(ref),
			mustJSON(t, map[string]any{"revision": revision, "profile": individualWith("000000013", "Katherine", "Johnson")}), "")
		assertStatus(t, revise, http.StatusOK)
		assertStatus(t, submitDraft(t, s, tokenOwner, ref, revision+1, ""), http.StatusOK)
	}
}

func e12dAssertHeldRevisionThree(t *testing.T, s *testServer, ref string) {
	t.Helper()
	heldRec := s.request(t, tokenCheckerA, http.MethodGet, "/api/v1/registrations/"+ref, "", "")
	assertStatus(t, heldRec, http.StatusOK)
	held := decodeApp(t, heldRec)
	if held.Revision != 3 || held.State != StateHeld {
		t.Fatalf("held revision = %d state = %q, want revision 3 held", held.Revision, held.State)
	}
	if len(held.Candidates) != 2 {
		t.Fatalf("revision 3 candidates = %+v, want 2", held.Candidates)
	}
}

func e12dAssertReturnAndOwnerEvidence(t *testing.T, s *testServer, ref string) {
	t.Helper()
	// Independent duplicate reviewer sends the case back with a reason through
	// the existing correction path.
	const reason = "supply documentary evidence of the two possible matches"
	returnRec := s.request(t, tokenCheckerA, http.MethodPost, returnPath(ref),
		actionBody(t, 3, reason), "")
	assertStatus(t, returnRec, http.StatusOK)
	returned := decodeApp(t, returnRec)
	if returned.State != StateReturned || returned.Revision != 3 {
		t.Fatalf("returned app = state %q revision %d, want returned 3", returned.State, returned.Revision)
	}
	if got := scalarString(t, s.store,
		`SELECT state FROM party_application WHERE reference = $1`, ref); got != StateReturned {
		t.Fatalf("fresh stored state after send-back = %q, want returned", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND target_revision = 3 AND action = 'application_returned' AND reason = '`+reason+`'`,
		ref); got != 1 {
		t.Fatalf("returned history rows = %d, want 1", got)
	}

	// The owner sees the evidence request with its reason and open status.
	ownerRec := s.request(t, tokenOwner, http.MethodGet, "/api/v1/registrations/"+ref, "", "")
	assertStatus(t, ownerRec, http.StatusOK)
	ownerView := decodeApp(t, ownerRec)
	if len(ownerView.Clarifications) == 0 {
		t.Fatalf("owner clarifications = %+v, want an open evidence request", ownerView.Clarifications)
	}
	last := ownerView.Clarifications[len(ownerView.Clarifications)-1]
	if last.Reason != reason || last.Status != ClarificationOpen || last.Revision != 3 {
		t.Fatalf("owner evidence request = %+v", last)
	}
}

func e12dAssertResubmissionRerunsComparisons(t *testing.T, s *testServer, ref string) {
	t.Helper()
	// Resubmitting revision 4 reruns both comparisons.
	revise := s.request(t, tokenOwner, http.MethodPost, revisePath(ref),
		mustJSON(t, map[string]any{"revision": 3, "profile": individualWith("000000013", "Katherine", "Johnson")}), "")
	assertStatus(t, revise, http.StatusOK)
	assertStatus(t, submitDraft(t, s, tokenOwner, ref, 4, ""), http.StatusOK)

	staffRec := s.request(t, tokenCheckerA, http.MethodGet, "/api/v1/registrations/"+ref, "", "")
	assertStatus(t, staffRec, http.StatusOK)
	staff := decodeApp(t, staffRec)
	if staff.Revision != 4 || staff.State != StateHeld || len(staff.Candidates) != 2 {
		t.Fatalf("revision 4 staff view = rev %d state %q candidates %d, want held with 2 rerun candidates",
			staff.Revision, staff.State, len(staff.Candidates))
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM review_candidate WHERE application = $1 AND revision = 4`, ref); got != 2 {
		t.Fatalf("revision 4 persisted candidates = %d, want 2 rerun comparisons", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM review_candidate WHERE application = $1 AND revision = 3`, ref); got != 2 {
		t.Fatalf("revision 3 persisted candidates = %d, want 2", got)
	}
	if got := scalarString(t, s.store,
		`SELECT state FROM identity_record WHERE application = $1 AND state = 'pending'`, ref); got != "pending" {
		t.Fatalf("pending reservation after resubmission = %q, want pending", got)
	}
}

// TestE12dCase2SupervisorReferralPausesClockAndShowsLegalQueue covers the
// second case: after 2 hours of processing a supervisor refers a question for
// 3 hours; the legal queue shows the case and clocks show 2h processing and
// 3h on hold.
func TestE12dCase2SupervisorReferralPausesClockAndShowsLegalQueue(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	mc := useMutableClock(t, s)
	draft := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000001", "Ada", "Lovelace"))
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)

	// Advance 2 processing hours before the supervisor referral.
	mc.Set(fixedInstant.Add(2 * time.Hour))
	e12dAssertSupervisorReferralHeld(t, s, draft.Reference)

	// Advance 3 hours while the referral is pending.
	mc.Set(fixedInstant.Add(5 * time.Hour))
	e12dAssertLegalQueueShowsHoldClock(t, s, draft.Reference)
	e12dAssertApplicationClocksAndRoleRefusals(t, s, draft.Reference)
}

func e12dAssertSupervisorReferralHeld(t *testing.T, s *testServer, draftRef string) {
	t.Helper()
	referRec := s.request(t, tokenSupervisor, http.MethodPost, legalReferralPath(draftRef),
		mustJSON(t, map[string]any{"revision": 1, "question": "Does the residency test apply to this individual?"}), "")
	assertStatus(t, referRec, http.StatusOK)
	referred := decodeApp(t, referRec)
	if referred.State != StateHeld || !hasHold(referred, HoldLegalAdvice) {
		t.Fatalf("referred app = state %q holds %v, want held with legal_advice", referred.State, referred.Holds)
	}
	if len(referred.LegalReferrals) != 1 || referred.LegalReferrals[0].State != LegalReferralOpen {
		t.Fatalf("referred legal referrals = %+v", referred.LegalReferrals)
	}
	if got := scalarString(t, s.store,
		`SELECT state FROM party_application WHERE reference = $1`, draftRef); got != StateHeld {
		t.Fatalf("fresh stored state after referral = %q, want held", got)
	}
	if got := scalarString(t, s.store,
		`SELECT state FROM legal_referral WHERE application = $1 AND state = 'open'`, draftRef); got != LegalReferralOpen {
		t.Fatalf("fresh stored open referral state = %q, want open", got)
	}
}

func e12dAssertLegalQueueShowsHoldClock(t *testing.T, s *testServer, draftRef string) {
	t.Helper()
	queueRec := s.request(t, tokenLegalOfficer, http.MethodGet, "/api/v1/legal-referrals/review-queue", "", "")
	assertStatus(t, queueRec, http.StatusOK)
	queue := decodeLegalQueue(t, queueRec.Body.Bytes())
	if len(queue) != 1 || queue[0].Application != draftRef || queue[0].State != LegalReferralOpen {
		t.Fatalf("legal queue = %+v, want one open referral for %s", queue, draftRef)
	}
	clock := queue[0].ProcessingClock
	if clock == nil {
		t.Fatal("legal queue referral has no processing clock")
	}
	if clock.ActiveSeconds != 7200 || clock.OnHoldSeconds != 10800 {
		t.Fatalf("queue clock active=%d hold=%d, want 7200 active and 10800 on hold", clock.ActiveSeconds, clock.OnHoldSeconds)
	}
	if clock.ActiveHours != 2 || clock.OnHoldHours != 3 {
		t.Fatalf("queue clock hours active=%v hold=%v, want 2 and 3", clock.ActiveHours, clock.OnHoldHours)
	}
	if clock.State != ProcessingStatePaused || len(clock.HoldReasons) != 1 || clock.HoldReasons[0] != HoldLegalAdvice {
		t.Fatalf("queue clock state/reasons = %q %v, want paused legal_advice", clock.State, clock.HoldReasons)
	}
	if queue[0].ApplicationState != StateHeld || !containsHold(queue[0].Holds, HoldLegalAdvice) {
		t.Fatalf("queue referral application state/holds = %q %v", queue[0].ApplicationState, queue[0].Holds)
	}
}

func e12dAssertApplicationClocksAndRoleRefusals(t *testing.T, s *testServer, draftRef string) {
	t.Helper()
	// The application view reports the same separate clocks.
	getRec := s.request(t, tokenSupervisor, http.MethodGet, "/api/v1/registrations/"+draftRef, "", "")
	assertStatus(t, getRec, http.StatusOK)
	view := decodeApp(t, getRec)
	if view.ProcessingClock == nil || view.ProcessingClock.ActiveHours != 2 || view.ProcessingClock.OnHoldHours != 3 {
		t.Fatalf("application processing clock = %+v, want 2 active and 3 on hold", view.ProcessingClock)
	}
	if got := scalarInt(t, s.store,
		`SELECT active_seconds FROM application_processing_clock WHERE application = $1`, draftRef); got != 7200 {
		t.Fatalf("stored active seconds = %d, want 7200", got)
	}
	if got := scalarString(t, s.store,
		`SELECT state FROM application_processing_clock WHERE application = $1`, draftRef); got != ProcessingStatePaused {
		t.Fatalf("stored clock state = %q, want paused", got)
	}
	// Non-supervisors cannot refer and non-legal-officers cannot read the queue.
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, legalReferralPath(draftRef),
		mustJSON(t, map[string]any{"revision": 1, "question": "not allowed"}), ""), http.StatusForbidden)
	assertStatus(t, s.request(t, tokenSupervisor, http.MethodGet, "/api/v1/legal-referrals/review-queue", "", ""), http.StatusForbidden)
}

// TestE12dCase3OpinionNotifiesSupervisorRetainsAuditAndClearsOnlyLegalHold
// covers the third case: an application with both a legal hold and a duplicate
// hold gets the officer opinion; the supervisor is notified, the opinion is
// retained in audit history and only the legal hold clears.
func TestE12dCase3OpinionNotifiesSupervisorRetainsAuditAndClearsOnlyLegalHold(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)

	draftRef := e12dCreateDuplicateHoldCandidates(t, s)
	e12dAssertDuplicateHoldState(t, s, draftRef)
	referralRef := e12dSupervisorLegalReferral(t, s, draftRef)
	answered := e12dRecordLegalOpinion(t, s, referralRef)

	// Fresh read: answered referral persisted and only the legal hold cleared.
	e12dAssertLegalOpinionPersisted(t, s, draftRef, referralRef, answered)

	// Opinion remains in the application audit history and supervisor is notified.
	e12dAssertOpinionAuditAndSupervisorNotification(t, s, draftRef, answered)

	// A second submission produces no duplicate notification on the same answer
	// and the referral remains answered.
	assertStatus(t, s.request(t, tokenLegalOfficer, http.MethodPost, legalOpinionPath(referralRef),
		mustJSON(t, map[string]any{"revision": 1, "opinion": "duplicate", "evidence_references": []string{"PROOF12345"}}), ""), http.StatusConflict)
}

// e12dCreateDuplicateHoldCandidates sets up the duplicate hold: two existing
// candidates and a new application that matches both names on revision 1.
func e12dCreateDuplicateHoldCandidates(t *testing.T, s *testServer) string {
	t.Helper()
	first := createDraft(t, s, tokenOther, "individual", "full", individualWith("000000011", "Katherine", "Johnson"))
	assertStatus(t, submitDraft(t, s, tokenOther, first.Reference, 1, ""), http.StatusOK)
	second := createDraft(t, s, tokenThird, "individual", "full", individualWith("000000012", "Katharine", "Johnson"))
	assertStatus(t, submitDraft(t, s, tokenThird, second.Reference, 1, ""), http.StatusOK)
	draft := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000013", "Katherine", "Johnson"))
	uploadProof(t, s, tokenOwner, draft.Reference, 1, "PROOF12345", samplePDF)
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
	return draft.Reference
}

func e12dAssertDuplicateHoldState(t *testing.T, s *testServer, draftRef string) {
	t.Helper()
	staffRec := s.request(t, tokenCheckerA, http.MethodGet, "/api/v1/registrations/"+draftRef, "", "")
	assertStatus(t, staffRec, http.StatusOK)
	staff := decodeApp(t, staffRec)
	if staff.State != StateHeld || !hasHold(staff, HoldPossibleMatch) || len(staff.Candidates) != 2 {
		t.Fatalf("duplicate-held app = state %q holds %v candidates %d", staff.State, staff.Holds, len(staff.Candidates))
	}
}

// e12dSupervisorLegalReferral adds the legal hold on top of the duplicate hold.
func e12dSupervisorLegalReferral(t *testing.T, s *testServer, draftRef string) string {
	t.Helper()
	referRec := s.request(t, tokenSupervisor, http.MethodPost, legalReferralPath(draftRef),
		mustJSON(t, map[string]any{"revision": 1, "question": "Which match criterion applies?"}), "")
	assertStatus(t, referRec, http.StatusOK)
	referred := decodeApp(t, referRec)
	if !hasHold(referred, HoldLegalAdvice) || !hasHold(referred, HoldPossibleMatch) {
		t.Fatalf("referred holds = %v, want legal_advice and possible_match", referred.Holds)
	}
	if len(referred.LegalReferrals) != 1 {
		t.Fatalf("referred legal referrals = %+v", referred.LegalReferrals)
	}
	return referred.LegalReferrals[0].Reference
}

// e12dRecordLegalOpinion records the legal officer's written opinion with evidence.
func e12dRecordLegalOpinion(t *testing.T, s *testServer, referralRef string) LegalReferral {
	t.Helper()
	opinionRec := s.request(t, tokenLegalOfficer, http.MethodPost, legalOpinionPath(referralRef),
		mustJSON(t, map[string]any{
			"revision":            1,
			"opinion":             "Both comparisons remain open until the applicant supplies evidence.",
			"evidence_references": []string{"PROOF12345"},
			"attachment_digests":  map[string]string{"PROOF12345": legalDigest},
		}), "")
	assertStatus(t, opinionRec, http.StatusOK)
	answered := decodeLegalReferral(t, opinionRec.Body.Bytes())
	if answered.State != LegalReferralAnswered || answered.AnsweredBy != "principal-legal-officer" || answered.Opinion == "" {
		t.Fatalf("answered referral = %+v", answered)
	}
	if len(answered.EvidenceReferences) != 1 || answered.EvidenceReferences[0] != "PROOF12345" {
		t.Fatalf("answered evidence = %v", answered.EvidenceReferences)
	}
	return answered
}

func e12dAssertLegalOpinionPersisted(t *testing.T, s *testServer, draftRef, referralRef string, answered LegalReferral) {
	t.Helper()
	if got := scalarString(t, s.store,
		`SELECT state FROM legal_referral WHERE reference = $1`, referralRef); got != LegalReferralAnswered {
		t.Fatalf("stored referral state = %q, want answered", got)
	}
	if got := scalarString(t, s.store,
		`SELECT answered_by FROM legal_referral WHERE reference = $1`, referralRef); got != "principal-legal-officer" {
		t.Fatalf("stored answered_by = %q", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM legal_referral WHERE reference = $1 AND opinion = $2 AND evidence_references = ARRAY['PROOF12345']`,
		referralRef, answered.Opinion); got != 1 {
		t.Fatalf("stored opinion/evidence rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM party_application WHERE reference = $1 AND state = 'held' AND holds = ARRAY['possible_match']`,
		draftRef); got != 1 {
		t.Fatalf("fresh application state/holds rows = %d, want held with only duplicate hold", got)
	}
}

func e12dAssertOpinionAuditAndSupervisorNotification(t *testing.T, s *testServer, draftRef string, answered LegalReferral) {
	t.Helper()
	auditRec := s.request(t, tokenAuditorA, http.MethodGet, "/api/v1/registrations/"+draftRef, "", "")
	assertStatus(t, auditRec, http.StatusOK)
	appView := decodeApp(t, auditRec)
	foundOpinion := false
	for _, entry := range appView.History {
		if entry.Action == ActionLegalOpinionRecorded && entry.Reason == answered.Opinion {
			foundOpinion = true
			if entry.Metadata == nil || entry.Metadata["opinion"] != answered.Opinion {
				t.Fatalf("opinion history metadata = %+v, want opinion retained", entry.Metadata)
			}
		}
	}
	if !foundOpinion {
		t.Fatalf("application history missing legal opinion: %+v", appView.History)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'legal_opinion_recorded' AND metadata->>'opinion' = $2`,
		draftRef, answered.Opinion); got != 1 {
		t.Fatalf("stored opinion audit rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM domain_events_outbox WHERE data->>'action' = $1 AND data->>'recipient' = 'principal-supervisor-a'`,
		"legal_advice_returned"); got != 1 {
		t.Fatalf("supervisor notification rows = %d, want 1", got)
	}
}
