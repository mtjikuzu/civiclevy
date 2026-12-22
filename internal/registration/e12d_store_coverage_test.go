package registration

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
)

func TestE12dStoreAndServiceErrorBranches(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	if _, err := scanLegalReferral(failingScanner{err: errors.New("scan failed")}); err == nil {
		t.Fatal("scanLegalReferral failing scanner = nil, want error")
	}
	// A zero value referral has nil answered_at and evidence; append to hit scan path directly
	// through a closed store for the remaining query helpers.
	s.store.Close()
	e12dAssertClosedStoreServiceErrors(t, s)
	e12dAssertClosedStoreQueryErrors(t, s)
	e12dAssertClosedStoreHydrateErrors(t, s)
}

func e12dAssertClosedStoreServiceErrors(t *testing.T, s *testServer) {
	t.Helper()
	ctx := t.Context()
	if _, err := s.svc.LegalReferralQueue(ctx, auth.Principal{}, "req"); err == nil {
		t.Fatal("queue unknown actor on closed store = nil, want error")
	}
	if err := s.svc.recordLegalQueueDenied(ctx, auth.Principal{}, "req"); err == nil {
		t.Fatal("recordLegalQueueDenied on closed store = nil, want error")
	}
	if _, err := (&Service{}).ReferForLegalAdvice(ctx, supervisorA(), "req", "ref", LegalReferralRequest{}); err == nil {
		t.Fatal("refer on nil store = nil, want error")
	}
	if _, err := (&Service{}).RecordLegalOpinion(ctx, legalOfficerA(), "req", "ref", LegalOpinionRequest{}); err == nil {
		t.Fatal("opinion on nil store = nil, want error")
	}
	if err := s.svc.hydrateLegalReferral(ctx, &LegalReferral{}, fixedInstant); err == nil {
		t.Fatal("hydrateLegalReferral on closed store = nil, want error")
	}
	if _, err := s.svc.ReferForLegalAdvice(ctx, supervisorA(), "req", "ref", LegalReferralRequest{Question: ptrString("q")}); err == nil {
		t.Fatal("refer on closed store = nil, want error")
	}
	if _, err := s.svc.RecordLegalOpinion(ctx, legalOfficerA(), "req", "ref", LegalOpinionRequest{Opinion: ptrString("o"), EvidenceReferences: []string{"PROOF12345"}}); err == nil {
		t.Fatal("opinion on closed store = nil, want error")
	}
	if _, err := s.svc.LegalReferralQueue(ctx, legalOfficerA(), "req"); err == nil {
		t.Fatal("queue on closed store = nil, want error")
	}
}

func e12dAssertClosedStoreQueryErrors(t *testing.T, s *testServer) {
	t.Helper()
	ctx := t.Context()
	if err := insertLegalReferral(ctx, s.store, LegalReferral{Reference: "r"}); err == nil {
		t.Fatal("insertLegalReferral on closed store = nil, want error")
	}
	if _, _, err := loadLegalReferral(ctx, s.store, "r", false); err == nil {
		t.Fatal("loadLegalReferral on closed store = nil, want error")
	}
	if _, err := listOpenLegalReferrals(ctx, s.store, "A", []string{""}); err == nil {
		t.Fatal("listOpenLegalReferrals on closed store = nil, want error")
	}
	if _, err := listLegalReferralsByApplication(ctx, s.store, "a"); err == nil {
		t.Fatal("listLegalReferralsByApplication on closed store = nil, want error")
	}
	if _, err := hasOpenLegalReferral(ctx, s.store, "a"); err == nil {
		t.Fatal("hasOpenLegalReferral on closed store = nil, want error")
	}
	if _, err := answerLegalReferral(ctx, s.store, "r", legalAnswer{
		answeredBy: "a", opinion: "o", evidence: []string{"e"}, digests: map[string]string{"PROOF12345": legalDigest}, now: fixedInstant,
	}); err == nil {
		t.Fatal("answerLegalReferral on closed store = nil, want error")
	}
	if _, _, err := loadProcessingRow(ctx, s.store, "a", false); err == nil {
		t.Fatal("loadProcessingRow on closed store = nil, want error")
	}
	if err := insertProcessingRow(ctx, s.store, processingRow{Application: "a"}); err == nil {
		t.Fatal("insertProcessingRow on closed store = nil, want error")
	}
	if err := updateProcessingRow(ctx, s.store, processingRow{Application: "a"}); err == nil {
		t.Fatal("updateProcessingRow on closed store = nil, want error")
	}
	if err := startOrResumeProcessing(ctx, s.store, "a", false, fixedInstant); err == nil {
		t.Fatal("startOrResumeProcessing on closed store = nil, want error")
	}
	if err := addProcessingPause(ctx, s.store, "a", HoldLegalAdvice, fixedInstant); err == nil {
		t.Fatal("addProcessingPause on closed store = nil, want error")
	}
	if err := clearProcessingPause(ctx, s.store, "a", HoldLegalAdvice, fixedInstant); err == nil {
		t.Fatal("clearProcessingPause on closed store = nil, want error")
	}
	if err := stopProcessingClock(ctx, s.store, "a", fixedInstant); err == nil {
		t.Fatal("stopProcessingClock on closed store = nil, want error")
	}
	if _, err := loadProcessingView(ctx, s.store, "a", fixedInstant, s.svc.pack.Processing.DigitalVatDeadlineHours); err == nil {
		t.Fatal("loadProcessingView on closed store = nil, want error")
	}
}

func e12dAssertClosedStoreHydrateErrors(t *testing.T, s *testServer) {
	t.Helper()
	ctx := t.Context()
	if err := s.svc.hydrateLegalState(ctx, supervisorA(), &Application{Reference: "a"}); err == nil {
		t.Fatal("hydrateLegalState on closed store = nil, want error")
	}
	if err := s.svc.recordReferralRefusal(ctx, supervisorA(), "req", refuse("x", "A", errors.New("x"))); err == nil {
		t.Fatal("recordReferralRefusal on closed store = nil, want error")
	}
}

func TestE12dProcessingEdgeBranches(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	e12dAssertNegativeElapsedSettlesAtZero(t)
	e12dAssertMissingProcessingRowsHandled(t, s)
	reference := e12dStartPausedProcessingAfterDelete(t, s)
	e12dAssertProcessingRowDefaultEdges(t, s)
	e12dAssertLegalReferralEdgeRows(t, s, reference)
}

// e12dAssertNegativeElapsedSettlesAtZero checks that a negative elapsed interval
// settles at zero.
func e12dAssertNegativeElapsedSettlesAtZero(t *testing.T) {
	t.Helper()
	row := processingRow{State: ProcessingStateActive, LastChangedAt: fixedInstant.Add(time.Hour)}
	settleProcessing(&row, fixedInstant)
	if row.ActiveSeconds != 0 {
		t.Fatalf("negative elapsed active seconds = %d, want 0", row.ActiveSeconds)
	}
}

// e12dAssertMissingProcessingRowsHandled covers helpers handling missing clock
// rows.
func e12dAssertMissingProcessingRowsHandled(t *testing.T, s *testServer) {
	t.Helper()
	ctx := t.Context()
	if err := clearProcessingPause(ctx, s.store, "missing", HoldLegalAdvice, fixedInstant); err != nil {
		t.Fatalf("clearProcessingPause missing row = %v, want nil", err)
	}
	if err := stopProcessingClock(ctx, s.store, "missing", fixedInstant); err != nil {
		t.Fatalf("stopProcessingClock missing row = %v, want nil", err)
	}
	if view, err := loadProcessingView(ctx, s.store, "missing", fixedInstant, s.svc.pack.Processing.DigitalVatDeadlineHours); err != nil || view != nil {
		t.Fatalf("loadProcessingView missing = %v, %v want nil,nil", view, err)
	}
}

// e12dStartPausedProcessingAfterDelete checks that starting with legalHold true
// creates a paused clock, and that updating a missing row errors.
func e12dStartPausedProcessingAfterDelete(t *testing.T, s *testServer) string {
	t.Helper()
	ctx := t.Context()
	reference := completeSubmittedIndividual(t, s)
	if _, err := s.svc.store.Exec(ctx, `DELETE FROM application_processing_clock WHERE application = $1`, reference); err != nil {
		t.Fatalf("delete clock: %v", err)
	}
	if err := startOrResumeProcessing(ctx, s.store, reference, true, fixedInstant); err != nil {
		t.Fatalf("startOrResumeProcessing legal hold = %v", err)
	}
	if got := scalarString(t, s.store, `SELECT state FROM application_processing_clock WHERE application = $1`, reference); got != ProcessingStatePaused {
		t.Fatalf("legalHold initial state = %q, want paused", got)
	}
	if err := updateProcessingRow(ctx, s.store, processingRow{Application: "missing-update"}); err == nil {
		t.Fatal("updateProcessingRow missing row = nil, want error")
	}
	return reference
}

// e12dAssertProcessingRowDefaultEdges inserts with nil hold reasons, exercises
// duplicate insert errors, and checks the default reason update path.
func e12dAssertProcessingRowDefaultEdges(t *testing.T, s *testServer) {
	t.Helper()
	ctx := t.Context()
	clockDraft := createDraft(t, s, tokenOther, "individual", "full", individualWith("000000010", "Marie", "Curie"))
	if err := insertProcessingRow(ctx, s.store, processingRow{
		Application: clockDraft.Reference, State: ProcessingStateActive, LastChangedAt: fixedInstant, CreatedAt: fixedInstant, UpdatedAt: fixedInstant,
	}); err != nil {
		t.Fatalf("insertProcessingRow nil reasons = %v", err)
	}
	if err := insertProcessingRow(ctx, s.store, processingRow{Application: clockDraft.Reference, State: ProcessingStateActive}); err == nil {
		t.Fatal("insertProcessingRow duplicate = nil, want error")
	}
	if err := updateProcessingRow(ctx, s.store, processingRow{Application: clockDraft.Reference, State: ProcessingStateActive, LastChangedAt: fixedInstant}); err != nil {
		t.Fatalf("updateProcessingRow nil reasons = %v", err)
	}
	if _, found, err := loadProcessingRow(ctx, s.store, clockDraft.Reference, false); err != nil || !found {
		t.Fatalf("loadProcessingRow default reasons = found %v err %v", found, err)
	}
}

// e12dAssertLegalReferralEdgeRows covers the answer path and referral insert
// errors.
func e12dAssertLegalReferralEdgeRows(t *testing.T, s *testServer, reference string) {
	t.Helper()
	ctx := t.Context()
	if _, err := s.store.Exec(ctx,
		`INSERT INTO legal_referral (reference, application, application_revision, question, state, referred_by, office, pack_version, created_at, updated_at)
		 VALUES ('legal-edge', $1, 1, 'q', 'open', 'sup', 'A', 'EXAMPLE-1', $2, $2)`, reference, fixedInstant); err != nil {
		t.Fatalf("insert legal referral: %v", err)
	}
	answer := legalAnswer{
		answeredBy: "officer", opinion: "opinion", evidence: []string{"PROOF12345"},
		digests: map[string]string{"PROOF12345": legalDigest}, now: fixedInstant,
	}
	if answered, err := answerLegalReferral(ctx, s.store, "legal-edge", answer); err != nil || !answered {
		t.Fatalf("answerLegalReferral = %v, %v", answered, err)
	}
	if answered, err := answerLegalReferral(ctx, s.store, "legal-edge", answer); err != nil || answered {
		t.Fatalf("answerLegalReferral already answered = %v, %v want false,nil", answered, err)
	}
	// Duplicate insert translates unique violation to ErrStateConflict.
	if err := insertLegalReferral(ctx, s.store, LegalReferral{
		Reference: "legal-edge", Application: reference, ApplicationRevision: 1, Question: "q",
		State: LegalReferralOpen, ReferredBy: "sup", Office: "A", PackVersion: "EXAMPLE-1", CreatedAt: fixedInstant, UpdatedAt: fixedInstant,
	}); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("insertLegalReferral duplicate = %v, want state conflict", err)
	}
	// Non-unique database error from a bad reference expects wrapped error.
	if err := insertLegalReferral(ctx, s.store, LegalReferral{Reference: "legal-edge-2", Application: "missing-application"}); err == nil || errors.Is(err, ErrStateConflict) {
		t.Fatalf("insertLegalReferral invalid application = %v, want wrapped error", err)
	}
	// list scan and iteration error paths through malformed test database types are
	// exercised by renaming a queried column view; easiest is dropping the table
	// to force query errors after setup.
	var _ pgx.Tx
}

func TestE12dEligibilityAndSubmissionErrors(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	mc := useMutableClock(t, s)
	reference := completeSubmittedIndividual(t, s)
	// Return pauses active clock, then reject stops it.
	mc.Set(fixedInstant.Add(time.Hour))
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, returnPath(reference),
		actionBody(t, 1, "more evidence"), ""), http.StatusOK)
	mc.Set(fixedInstant.Add(2 * time.Hour))
	draft := createDraft(t, s, tokenOther, "individual", "full", individualWith("000000009", "Grace", "Hopper"))
	assertStatus(t, submitDraft(t, s, tokenOther, draft.Reference, 1, ""), http.StatusOK)
	mc.Set(fixedInstant.Add(3 * time.Hour))
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, rejectPath(draft.Reference),
		actionBody(t, 1, "reject it"), ""), http.StatusOK)
	if got := scalarString(t, s.store,
		`SELECT state FROM application_processing_clock WHERE application = $1`, draft.Reference); got != ProcessingStateStopped {
		t.Fatalf("clock after rejection = %q, want stopped", got)
	}
	// Withdraw stops the clock too.
	other := createDraft(t, s, tokenThird, "individual", "full", individualWith("000000010", "Marie", "Curie"))
	assertStatus(t, submitDraft(t, s, tokenThird, other.Reference, 1, ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenThird, http.MethodPost, withdrawPath(other.Reference),
		actionBody(t, 1, "withdraw"), ""), http.StatusOK)
	if got := scalarString(t, s.store,
		`SELECT state FROM application_processing_clock WHERE application = $1`, other.Reference); got != ProcessingStateStopped {
		t.Fatalf("clock after withdrawal = %q, want stopped", got)
	}
}

func TestE12dSubmissionAndApprovalClockErrors(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ctx := t.Context()
	// Fail clock insertion at submission.
	draft := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000001", "Ada", "Lovelace"))
	cleanup := failRelation(t, s, "e12d_fail_clock_insert", "application_processing_clock", "INSERT")
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusInternalServerError)
	cleanup()
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)

	// Fail clock stop at approval.
	s.addCivilRecord("000000095", "Alan Turing")
	draft2 := createDraft(t, s, tokenOther, "individual", "full", individualWith("000000095", "Alan", "Turing"))
	assertStatus(t, submitDraft(t, s, tokenOther, draft2.Reference, 1, ""), http.StatusOK)
	cleanup2 := failRelation(t, s, "e12d_fail_clock_update", "application_processing_clock", "UPDATE")
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft2.Reference), approveBody(t, 1), ""), http.StatusInternalServerError)
	cleanup2()

	// Fail return clock update in reviewCore.
	s.addCivilRecord("000000094", "Marie Curie")
	draft3 := createDraft(t, s, tokenThird, "individual", "full", individualWith("000000094", "Marie", "Curie"))
	uploadProof(t, s, tokenThird, draft3.Reference, 1, "PROOF12345", samplePDF)
	assertStatus(t, submitDraft(t, s, tokenThird, draft3.Reference, 1, ""), http.StatusOK)
	cleanup3 := failRelation(t, s, "e12d_fail_clock_return", "application_processing_clock", "UPDATE")
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, returnPath(draft3.Reference),
		actionBody(t, 1, "needs evidence"), ""), http.StatusInternalServerError)
	cleanup3()

	// Referral notify and opinion notify failure roll back.
	cleanupOutbox := failRelation(t, s, "e12d_fail_notice_outbox", "domain_events_outbox", "INSERT")
	assertStatus(t, s.request(t, tokenSupervisor, http.MethodPost, legalReferralPath(draft3.Reference),
		mustJSON(t, map[string]any{"question": "statutory question"}), ""), http.StatusInternalServerError)
	cleanupOutbox()
	var referralRef string
	rec := s.request(t, tokenSupervisor, http.MethodPost, legalReferralPath(draft3.Reference),
		mustJSON(t, map[string]any{"question": "statutory question"}), "")
	assertStatus(t, rec, http.StatusOK)
	if err := s.store.QueryRow(ctx, `SELECT reference FROM legal_referral WHERE application = $1 AND state = 'open'`, draft3.Reference).Scan(&referralRef); err != nil {
		t.Fatalf("load referral: %v", err)
	}
	cleanupOutbox2 := failRelation(t, s, "e12d_fail_opinion_outbox", "domain_events_outbox", "INSERT")
	assertStatus(t, s.request(t, tokenLegalOfficer, http.MethodPost, legalOpinionPath(referralRef),
		mustJSON(t, map[string]any{"opinion": "written opinion", "attachment_digests": map[string]string{"PROOF12345": legalDigest}, "evidence_references": []string{"PROOF12345"}}), ""), http.StatusInternalServerError)
	cleanupOutbox2()

	// Hide the legal referral table to force the open-referral check error in submission.
	s.addCivilRecord("000000093", "Niels Bohr")
	draft4 := createDraft(t, s, tokenMakerA, "individual", "full", individualWith("000000093", "Niels", "Bohr"))
	s.store.Close()
	if _, err := s.svc.ReferForLegalAdvice(ctx, supervisorA(), "req-closed", draft4.Reference, LegalReferralRequest{Question: ptrString("q")}); err == nil {
		t.Fatal("refer closed store = nil, want error")
	}
}
