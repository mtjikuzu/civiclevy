package registration

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func legalOfficerA() auth.Principal {
	return auth.Principal{
		ID: "principal-legal-officer", Roles: []auth.Role{auth.RoleLegalOfficer},
		Office: "A", Offices: []auth.Office{"A"},
	}
}

func legalOfficerB() auth.Principal {
	return auth.Principal{
		ID: "principal-legal-officer-b", Roles: []auth.Role{auth.RoleLegalOfficer},
		Office: "B", Offices: []auth.Office{"B"},
	}
}

func supervisorA() auth.Principal {
	return auth.Principal{
		ID: "principal-supervisor-a", Roles: []auth.Role{auth.RoleSupervisor},
		Office: "A", Offices: []auth.Office{"A"},
	}
}

func supervisorB() auth.Principal {
	return auth.Principal{
		ID: "principal-supervisor-b", Roles: []auth.Role{auth.RoleSupervisor},
		Office: "B", Offices: []auth.Office{"B"},
	}
}

// failRelation makes every insert or update on table fail until the returned
// cleanup drops the trigger.
func failRelation(t *testing.T, s *testServer, name, table, event string) func() {
	t.Helper()
	execR7bSQL(t, s, `CREATE FUNCTION `+name+`() RETURNS trigger LANGUAGE plpgsql AS $$
	BEGIN
		RAISE EXCEPTION 'forced failure';
	END; $$`)
	execR7bSQL(t, s, `CREATE TRIGGER `+name+` BEFORE `+event+` ON `+table+`
		FOR EACH ROW EXECUTE FUNCTION `+name+`()`)
	return func() {
		execR7bSQL(t, s, `DROP TRIGGER `+name+` ON `+table+` `)
	}
}

func openReferralFor(t *testing.T, s *testServer, reference, question string) LegalReferral {
	t.Helper()
	rec := s.request(t, tokenSupervisor, http.MethodPost, legalReferralPath(reference),
		mustJSON(t, map[string]any{"question": question}), "")
	assertStatus(t, rec, http.StatusOK)
	var referral LegalReferral
	err := s.store.QueryRow(t.Context(),
		`SELECT reference, application, application_revision, question, state, referred_by, office,
		        answered_by, opinion, evidence_references, answered_at, pack_version, created_at, updated_at
		 FROM legal_referral WHERE application = $1 AND state = 'open'`, reference).Scan(
		&referral.Reference, &referral.Application, &referral.ApplicationRevision, &referral.Question,
		&referral.State, &referral.ReferredBy, &referral.Office, &referral.AnsweredBy, &referral.Opinion,
		&referral.EvidenceReferences, &referral.AnsweredAt, &referral.PackVersion, &referral.CreatedAt, &referral.UpdatedAt)
	if err != nil {
		t.Fatalf("load open referral: %v", err)
	}
	return referral
}

func TestE12dReferralRequestValidationAndRefusals(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	reference := completeSubmittedIndividual(t, s)

	assertStatus(t, s.request(t, tokenSupervisor, http.MethodGet, legalReferralPath(reference), "", ""), http.StatusMethodNotAllowed)
	assertStatus(t, s.request(t, "", http.MethodPost, legalReferralPath(reference), `{"question":"q"}`, ""), http.StatusUnauthorized)
	assertStatus(t, s.request(t, tokenSupervisor, http.MethodPost, legalReferralPath(reference), "{", ""), http.StatusBadRequest)
	assertStatus(t, s.request(t, tokenSupervisor, http.MethodPost, legalReferralPath("missing-app"),
		mustJSON(t, map[string]any{"question": "is this valid?"}), ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenSupervisor, http.MethodPost, legalReferralPath(reference),
		mustJSON(t, map[string]any{}), ""), http.StatusUnprocessableEntity)
	assertStatus(t, s.request(t, tokenSupervisor, http.MethodPost, legalReferralPath(reference),
		mustJSON(t, map[string]any{"question": "   "}), ""), http.StatusUnprocessableEntity)
	assertStatus(t, s.request(t, tokenSupervisor, http.MethodPost, legalReferralPath(reference),
		mustJSON(t, map[string]any{"question": strings.Repeat("a", legalQuestionMaxRunes+1)}), ""), http.StatusUnprocessableEntity)
	assertStatus(t, s.request(t, tokenSupervisor, http.MethodPost, legalReferralPath(reference),
		mustJSON(t, map[string]any{"revision": 9, "question": "stale?"}), ""), http.StatusConflict)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, legalReferralPath(reference),
		mustJSON(t, map[string]any{"question": "forbidden"}), ""), http.StatusForbidden)

	if _, err := s.svc.ReferForLegalAdvice(t.Context(), supervisorB(), "req-wrong-office", reference,
		LegalReferralRequest{Question: ptrString("question")}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("refer wrong office = %v, want not found", err)
	}

	// A draft application cannot be referred.
	draft := createDraft(t, s, tokenOther, "individual", "full", individualWith("000000001", "Ada", "Lovelace"))
	assertStatus(t, s.request(t, tokenSupervisor, http.MethodPost, legalReferralPath(draft.Reference),
		mustJSON(t, map[string]any{"question": "draft question"}), ""), http.StatusConflict)
	if _, err := s.svc.ReferForLegalAdvice(t.Context(), supervisorA(), "req-stale", reference,
		LegalReferralRequest{Revision: ptrInt(99), Question: ptrString("stale")}); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("refer stale revision = %v, want stale", err)
	}

	openReferralFor(t, s, reference, "Does residency apply?")
	assertStatus(t, s.request(t, tokenSupervisor, http.MethodPost, legalReferralPath(reference),
		mustJSON(t, map[string]any{"question": "second open referral"}), ""), http.StatusConflict)

	if got := s.svc.referralPackVersion(""); got != s.pack.Edition {
		t.Fatalf("referralPackVersion empty = %q, want %q", got, s.pack.Edition)
	}
	plain := errors.New("plain")
	if err := s.svc.recordReferralRefusal(t.Context(), supervisorA(), "req-refusal", plain); !errors.Is(err, plain) {
		t.Fatalf("recordReferralRefusal plain error = %v, want plain", err)
	}
}

func ptrString(value string) *string { return &value }
func ptrInt(value int) *int          { return &value }

func TestE12dLegalQueueAndOpinionValidationAndRefusals(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	reference := submitForDeadline(t, s)

	assertStatus(t, s.request(t, tokenSupervisor, http.MethodPost, "/api/v1/legal-referrals/review-queue", "", ""), http.StatusMethodNotAllowed)
	assertStatus(t, s.request(t, "", http.MethodGet, "/api/v1/legal-referrals/review-queue", "", ""), http.StatusUnauthorized)
	assertStatus(t, s.request(t, tokenSupervisor, http.MethodGet, "/api/v1/legal-referrals/review-queue", "", ""), http.StatusForbidden)
	assertStatus(t, s.request(t, tokenLegalOfficer, http.MethodGet, "/api/v1/legal-referrals/review-queue", "", ""), http.StatusOK)

	if _, err := s.svc.ReferForLegalAdvice(t.Context(), legalOfficerA(), "req-role", reference,
		LegalReferralRequest{Question: ptrString("question")}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("refer by legal officer = %v, want forbidden", err)
	}
	if _, err := s.svc.LegalReferralQueue(t.Context(), auth.Principal{}, "req-queue-role"); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("queue empty actor = %v, want forbidden", err)
	}

	referral := openReferralFor(t, s, reference, "Which statutory test applies?")
	opinionPath := legalOpinionPath(referral.Reference)

	assertStatus(t, s.request(t, tokenLegalOfficer, http.MethodGet, opinionPath, "", ""), http.StatusMethodNotAllowed)
	assertStatus(t, s.request(t, "", http.MethodPost, opinionPath, "{}", ""), http.StatusUnauthorized)
	assertStatus(t, s.request(t, tokenLegalOfficer, http.MethodPost, opinionPath, "{", ""), http.StatusBadRequest)
	assertStatus(t, s.request(t, tokenSupervisor, http.MethodPost, opinionPath,
		mustJSON(t, map[string]any{"opinion": "not allowed", "evidence_references": []string{"PROOF12345"}}), ""), http.StatusForbidden)
	assertStatus(t, s.request(t, tokenLegalOfficer, http.MethodPost, legalOpinionPath("missing-referral"),
		mustJSON(t, map[string]any{"opinion": "x", "evidence_references": []string{"PROOF12345"}}), ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenLegalOfficer, http.MethodPost, opinionPath,
		mustJSON(t, map[string]any{"evidence_references": []string{"PROOF12345"}}), ""), http.StatusUnprocessableEntity)
	assertStatus(t, s.request(t, tokenLegalOfficer, http.MethodPost, opinionPath,
		mustJSON(t, map[string]any{"opinion": "  ", "evidence_references": []string{"PROOF12345"}}), ""), http.StatusUnprocessableEntity)
	assertStatus(t, s.request(t, tokenLegalOfficer, http.MethodPost, opinionPath,
		mustJSON(t, map[string]any{"opinion": strings.Repeat("a", legalOpinionMaxRunes+1), "evidence_references": []string{"PROOF12345"}}), ""), http.StatusUnprocessableEntity)
	assertStatus(t, s.request(t, tokenLegalOfficer, http.MethodPost, opinionPath,
		mustJSON(t, map[string]any{"opinion": "valid", "evidence_references": []string{}}), ""), http.StatusUnprocessableEntity)
	assertStatus(t, s.request(t, tokenLegalOfficer, http.MethodPost, opinionPath,
		mustJSON(t, map[string]any{"opinion": "valid", "evidence_references": []string{""}}), ""), http.StatusUnprocessableEntity)
	assertStatus(t, s.request(t, tokenLegalOfficer, http.MethodPost, opinionPath,
		mustJSON(t, map[string]any{"opinion": "valid", "evidence_references": []string{"bad!"}}), ""), http.StatusUnprocessableEntity)
	assertStatus(t, s.request(t, tokenLegalOfficer, http.MethodPost, opinionPath,
		mustJSON(t, map[string]any{"revision": 99, "opinion": "valid", "evidence_references": []string{"PROOF12345"}}), ""), http.StatusConflict)

	// Legal officer from another office cannot see or answer this referral.
	if _, err := s.svc.RecordLegalOpinion(t.Context(), legalOfficerB(), "req-office", referral.Reference,
		LegalOpinionRequest{Opinion: ptrString("answer"), EvidenceReferences: []string{"PROOF12345"}}); !errors.Is(err, ErrLegalReferralNotFound) {
		t.Fatalf("answer wrong office = %v, want referral not found", err)
	}

	assertStatus(t, s.request(t, tokenLegalOfficer, http.MethodPost, opinionPath,
		mustJSON(t, map[string]any{"opinion": "valid opinion", "attachment_digests": map[string]string{"PROOF12345": legalDigest}, "evidence_references": []string{"PROOF12345"}}), ""), http.StatusOK)
	if _, err := s.svc.RecordLegalOpinion(t.Context(), legalOfficerA(), "req-answered", referral.Reference,
		LegalOpinionRequest{Opinion: ptrString("again"), EvidenceReferences: []string{"PROOF12345"}}); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("answer answered referral = %v, want state conflict", err)
	}
	if _, err := s.svc.RecordLegalOpinion(t.Context(), auth.Principal{}, "req-role", referral.Reference,
		LegalOpinionRequest{Opinion: ptrString("again"), EvidenceReferences: []string{"PROOF12345"}}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("answer empty actor = %v, want forbidden", err)
	}
}

func TestE12dCase4DigitalVatBothRequestsPauseUntilAllArrive(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	mc := useMutableClock(t, s)
	draft := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000001", "Ada", "Lovelace"))
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)

	mc.Set(fixedInstant.Add(1 * time.Hour))
	openReferralFor(t, s, draft.Reference, "Does residency apply?")
	mc.Set(fixedInstant.Add(2 * time.Hour))
	returnRec := s.request(t, tokenCheckerA, http.MethodPost, returnPath(draft.Reference),
		actionBody(t, 1, "supply documentary evidence"), "")
	assertStatus(t, returnRec, http.StatusOK)
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM application_processing_clock WHERE application = $1 AND state = 'paused'
		 AND hold_reasons @> ARRAY['legal_advice','applicant_evidence']`, draft.Reference); got != 1 {
		t.Fatalf("paused for both request reasons = %d, want 1", got)
	}
	mc.Set(fixedInstant.Add(4 * time.Hour))
	revise := s.request(t, tokenOwner, http.MethodPost, revisePath(draft.Reference),
		mustJSON(t, map[string]any{"revision": 1, "profile": individualWith("000000001", "Ada", "Lovelace")}), "")
	assertStatus(t, revise, http.StatusOK)
	uploadProof(t, s, tokenOwner, draft.Reference, 2, "PROOF12345", samplePDF)
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 2, ""), http.StatusOK)
	if got := scalarString(t, s.store,
		`SELECT state FROM party_application WHERE reference = $1`, draft.Reference); got != StateHeld {
		t.Fatalf("resubmitted state with legal hold = %q, want held", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM application_processing_clock WHERE application = $1 AND hold_reasons = ARRAY['legal_advice']`, draft.Reference); got != 1 {
		t.Fatalf("clock paused only for legal advice after resubmit = %d, want 1", got)
	}
	mc.Set(fixedInstant.Add(5 * time.Hour))
	var referralRef string
	if err := s.store.QueryRow(t.Context(),
		`SELECT reference FROM legal_referral WHERE application = $1 AND state = 'open'`, draft.Reference).Scan(&referralRef); err != nil {
		t.Fatalf("load referral: %v", err)
	}
	opinion := s.request(t, tokenLegalOfficer, http.MethodPost, legalOpinionPath(referralRef),
		mustJSON(t, map[string]any{"revision": 2, "opinion": "Residency applies.", "attachment_digests": map[string]string{"PROOF12345": legalDigest}, "evidence_references": []string{"PROOF12345"}}), "")
	assertStatus(t, opinion, http.StatusOK)
	if got := scalarString(t, s.store,
		`SELECT state FROM party_application WHERE reference = $1`, draft.Reference); got != StateSubmitted {
		t.Fatalf("state after opinion = %q, want submitted", got)
	}
	if got := scalarString(t, s.store,
		`SELECT state FROM application_processing_clock WHERE application = $1`, draft.Reference); got != ProcessingStateActive {
		t.Fatalf("clock state after both requests arrived = %q, want active", got)
	}
	mc.Set(fixedInstant.Add(6 * time.Hour))
	getRec := s.request(t, tokenSupervisor, http.MethodGet, "/api/v1/registrations/"+draft.Reference, "", "")
	assertStatus(t, getRec, http.StatusOK)
	clockView := decodeApp(t, getRec).ProcessingClock
	if clockView == nil || clockView.ActiveSeconds != 7200 || clockView.OnHoldSeconds != 14400 {
		t.Fatalf("clock after resume = %+v, want 7200 active and 14400 on hold", clockView)
	}
}
