package registration

import (
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/duplicate"
)

func e12cResolve(t *testing.T, s *testServer, application, candidate, reason string) Application {
	t.Helper()
	rec := s.request(t, tokenCheckerA, http.MethodPost,
		"/api/v1/registrations/"+application+"/candidates/"+candidate+"/resolve",
		mustJSON(t, map[string]any{"revision": 1, "resolution": "distinct", "reason": reason}), "")
	assertStatus(t, rec, http.StatusOK)
	return decodeApp(t, rec)
}

// TestE12cCase1BlockingScoreHoldsUntilClearance proves a 95 match holds the
// application, is not shown to applicants or makers, and cannot complete
// without clearance.
func TestE12cCase1BlockingScoreHoldsUntilClearance(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	first := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000011", "Katherine", "Johnson"))
	assertStatus(t, submitDraft(t, s, tokenOwner, first.Reference, 1, ""), http.StatusOK)
	firstApp := s.request(t, tokenOwner, http.MethodGet, "/api/v1/registrations/"+first.Reference, "", "")
	assertStatus(t, firstApp, http.StatusOK)
	if decodeApp(t, firstApp).State != StateSubmitted {
		t.Fatalf("first application = %s, want submitted", decodeApp(t, firstApp).State)
	}

	blocking := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000012", "Katharine", "Johnson"))
	submitRec := submitDraft(t, s, tokenOwner, blocking.Reference, 1, "")
	assertStatus(t, submitRec, http.StatusOK)
	held := decodeApp(t, submitRec)
	if held.State != StateHeld || len(held.Holds) != 1 || held.Holds[0] != HoldPossibleMatch {
		t.Fatalf("blocking submission = %+v, want held possible_match", held)
	}
	if len(held.Candidates) != 0 {
		t.Fatalf("applicant response exposed candidates: %+v", held.Candidates)
	}
	if got := scalarString(t, s.store,
		`SELECT state FROM party_application WHERE reference = $1`, blocking.Reference); got != StateHeld {
		t.Fatalf("stored state = %q, want held", got)
	}

	makerRec := s.request(t, tokenMakerA, http.MethodGet, "/api/v1/registrations/"+blocking.Reference, "", "")
	assertStatus(t, makerRec, http.StatusOK)
	if decodeApp(t, makerRec).Candidates != nil && len(decodeApp(t, makerRec).Candidates) != 0 {
		t.Fatalf("maker saw possible-match candidates: %+v", decodeApp(t, makerRec).Candidates)
	}

	checkerRec := s.request(t, tokenCheckerA, http.MethodGet, "/api/v1/registrations/"+blocking.Reference, "", "")
	assertStatus(t, checkerRec, http.StatusOK)
	checkerView := decodeApp(t, checkerRec)
	if len(checkerView.Candidates) != 1 {
		t.Fatalf("scoped reviewer candidates = %+v, want one blocking comparison", checkerView.Candidates)
	}
	candidate := checkerView.Candidates[0]
	if candidate.MatchBand != duplicate.MatchBandBlocking || candidate.Score != 95 ||
		len(candidate.FieldScores) != 1 {
		t.Fatalf("blocking candidate = %+v", candidate)
	}
	field := candidate.FieldScores[0]
	if field.ApplicationValue != "katharine johnson" || field.CandidateValue != "katherine johnson" ||
		field.Score != 95 || field.Field != "official_name:official_name" {
		t.Fatalf("blocking field score = %+v", field)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM review_candidate WHERE application = $1 AND revision = 1 AND match_band = 'blocking' AND score = 95 AND field_scores->0->>'field' = 'official_name:official_name'`,
		blocking.Reference); got != 1 {
		t.Fatalf("fresh persisted blocking candidate rows = %d, want 1", got)
	}

	approveRec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(blocking.Reference), approveBody(t, 1), "")
	assertStatus(t, approveRec, http.StatusConflict)
	if got := scalarInt(t, s.store, `SELECT count(*) FROM taxpayer`); got != 0 {
		t.Fatalf("taxpayer rows before clearance = %d, want 0", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party`); got != 0 {
		t.Fatalf("party rows before clearance = %d, want 0", got)
	}
}

// TestE12cCase2OnlyAdvisoryScoreShowsAndNeitherBlocks proves a 79 match is
// absent, a 90 match is an advisory comparison with field scores, and neither
// score alone blocks approval.
func TestE12cCase2OnlyAdvisoryScoreShowsAndNeitherBlocks(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	s.addCivilRecord("000000021", "eatherine Jehnson")
	s.addCivilRecord("000000022", "Kathoxine Johnson")
	existing := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000011", "Katherine", "Johnson"))
	assertStatus(t, submitDraft(t, s, tokenOwner, existing.Reference, 1, ""), http.StatusOK)

	below := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000021", "eatherine", "Jehnson"))
	belowSubmit := submitDraft(t, s, tokenOwner, below.Reference, 1, "")
	assertStatus(t, belowSubmit, http.StatusOK)
	belowApp := decodeApp(t, belowSubmit)
	if belowApp.State != StateSubmitted || len(belowApp.Holds) != 0 || len(belowApp.Candidates) != 0 {
		t.Fatalf("79 application = %+v, want submitted with no holds or candidates", belowApp)
	}
	belowCheck := s.request(t, tokenCheckerA, http.MethodGet, "/api/v1/registrations/"+below.Reference, "", "")
	assertStatus(t, belowCheck, http.StatusOK)
	if len(decodeApp(t, belowCheck).Candidates) != 0 {
		t.Fatalf("79 score appeared as comparison: %+v", decodeApp(t, belowCheck).Candidates)
	}

	advisory := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000022", "Kathoxine", "Johnson"))
	advisorySubmit := submitDraft(t, s, tokenOwner, advisory.Reference, 1, "")
	assertStatus(t, advisorySubmit, http.StatusOK)
	advisoryApp := decodeApp(t, advisorySubmit)
	if advisoryApp.State != StateSubmitted || len(advisoryApp.Holds) != 0 {
		t.Fatalf("90 application = %+v, want submitted with no holds", advisoryApp)
	}
	advisoryCheck := s.request(t, tokenCheckerA, http.MethodGet, "/api/v1/registrations/"+advisory.Reference, "", "")
	assertStatus(t, advisoryCheck, http.StatusOK)
	candidates := decodeApp(t, advisoryCheck).Candidates
	if len(candidates) != 1 {
		t.Fatalf("90 application candidates = %+v, want one advisory comparison", candidates)
	}
	candidate := candidates[0]
	if candidate.MatchBand != duplicate.MatchBandAdvisory || candidate.Score != 90 ||
		len(candidate.FieldScores) != 1 || candidate.FieldScores[0].ApplicationValue != "kathoxine johnson" ||
		candidate.FieldScores[0].CandidateValue != "katherine johnson" || candidate.FieldScores[0].Score != 90 {
		t.Fatalf("advisory comparison = %+v", candidate)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM review_candidate WHERE application = $1 AND revision = 1 AND match_band = 'advisory' AND score = 90`,
		advisory.Reference); got != 1 {
		t.Fatalf("fresh advisory rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM review_candidate WHERE application = $1 AND revision = 1`,
		below.Reference); got != 0 {
		t.Fatalf("fresh below-advisory rows = %d, want 0", got)
	}

	approveBelow := s.request(t, tokenCheckerA, http.MethodPost, approvePath(below.Reference), approveBody(t, 1), "")
	assertStatus(t, approveBelow, http.StatusOK)
	if decodeApp(t, approveBelow).State != StateCompleted {
		t.Fatalf("79 application approval = %+v, want completed", decodeApp(t, approveBelow))
	}
	approveAdvisory := s.request(t, tokenCheckerA, http.MethodPost, approvePath(advisory.Reference), approveBody(t, 1), "")
	assertStatus(t, approveAdvisory, http.StatusOK)
	if decodeApp(t, approveAdvisory).State != StateCompleted {
		t.Fatalf("90 application approval = %+v, want completed", decodeApp(t, approveAdvisory))
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM taxpayer`); got != 2 {
		t.Fatalf("taxpayer rows after advisory approvals = %d, want 2", got)
	}
	if got := scalarString(t, s.store,
		`SELECT state FROM party_application WHERE reference = $1`, advisory.Reference); got != StateCompleted {
		t.Fatalf("stored advisory state = %q, want completed", got)
	}
}

// TestE12cCase3ReviewerClearsRemainingMatchReturnsToSubmitted proves one
// remaining match cleared with a reason returns the application to Submitted
// with reviewer and justification preserved in history.
func TestE12cCase3ReviewerClearsRemainingMatchReturnsToSubmitted(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	first := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000011", "Katherine", "Johnson"))
	assertStatus(t, submitDraft(t, s, tokenOwner, first.Reference, 1, ""), http.StatusOK)
	heldDraft := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000012", "Katharine", "Johnson"))
	heldSubmit := submitDraft(t, s, tokenOwner, heldDraft.Reference, 1, "")
	assertStatus(t, heldSubmit, http.StatusOK)
	held := decodeApp(t, heldSubmit)
	if held.State != StateHeld || len(held.Holds) != 1 || held.Holds[0] != HoldPossibleMatch {
		t.Fatalf("held application = %+v, want one remaining possible_match hold", held)
	}
	checkerRec := s.request(t, tokenCheckerA, http.MethodGet, "/api/v1/registrations/"+heldDraft.Reference, "", "")
	assertStatus(t, checkerRec, http.StatusOK)
	candidates := decodeApp(t, checkerRec).Candidates
	if len(candidates) != 1 {
		t.Fatalf("held candidates = %+v, want one remaining match", candidates)
	}
	candidateRef := candidates[0].CandidateReference
	justification := "birth date and documentary evidence confirm a different person"
	cleared := e12cResolve(t, s, heldDraft.Reference, candidateRef, justification)
	if cleared.State != StateSubmitted || len(cleared.Holds) != 0 {
		t.Fatalf("cleared application = %+v, want submitted with no holds", cleared)
	}
	if got := scalarString(t, s.store,
		`SELECT state FROM party_application WHERE reference = $1`, heldDraft.Reference); got != StateSubmitted {
		t.Fatalf("fresh stored state = %q, want submitted", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM review_candidate WHERE application = $1 AND revision = 1 AND candidate_reference = $2 AND resolution = 'distinct' AND reviewer = 'principal-checker-a' AND resolution_reason = $3`,
		heldDraft.Reference, candidateRef, justification); got != 1 {
		t.Fatalf("fresh resolved candidate rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'review_candidate_resolved' AND actor = 'principal-checker-a' AND reason = $2`,
		heldDraft.Reference, justification); got != 1 {
		t.Fatalf("resolution history rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'application_submitted' AND previous_state = 'held' AND next_state = 'submitted' AND actor = 'principal-checker-a'`,
		heldDraft.Reference); got != 1 {
		t.Fatalf("held-to-submitted history rows = %d, want 1", got)
	}
}

// TestE12cOnlyScopedReviewersSeeSideBySideFields proves the side-by-side field
// scores are visible to a same-office auditor and checker, and that other
// applicants, makers and out-of-office reviewers are refused the comparison.
func TestE12cOnlyScopedReviewersSeeSideBySideFields(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	first := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000011", "Katherine", "Johnson"))
	assertStatus(t, submitDraft(t, s, tokenOwner, first.Reference, 1, ""), http.StatusOK)
	blocking := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000012", "Katharine", "Johnson"))
	assertStatus(t, submitDraft(t, s, tokenOwner, blocking.Reference, 1, ""), http.StatusOK)
	path := "/api/v1/registrations/" + blocking.Reference

	auditorRec := s.request(t, tokenAuditorA, http.MethodGet, path, "", "")
	assertStatus(t, auditorRec, http.StatusOK)
	auditorView := decodeApp(t, auditorRec)
	if len(auditorView.Candidates) != 1 || auditorView.Candidates[0].MatchBand != duplicate.MatchBandBlocking ||
		len(auditorView.Candidates[0].FieldScores) != 1 {
		t.Fatalf("scoped auditor candidates = %+v, want one blocking comparison with field scores", auditorView.Candidates)
	}
	if field := auditorView.Candidates[0].FieldScores[0]; field.Field != "official_name:official_name" ||
		field.ApplicationValue != "katharine johnson" || field.CandidateValue != "katherine johnson" || field.Score != 95 {
		t.Fatalf("auditor field score = %+v", field)
	}

	for _, tc := range []struct {
		name  string
		token string
		want  int
	}{
		{name: "other applicant", token: tokenOther, want: http.StatusNotFound},
		{name: "maker same office", token: tokenMakerA, want: http.StatusOK},
		{name: "checker other office", token: tokenCheckerB, want: http.StatusNotFound},
		{name: "maker other office", token: tokenMakerB, want: http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := s.request(t, tc.token, http.MethodGet, path, "", "")
			assertStatus(t, rec, tc.want)
			if tc.want == http.StatusOK {
				if got := decodeApp(t, rec).Candidates; len(got) != 0 {
					t.Fatalf("maker/same-office response exposed candidates: %+v", got)
				}
			}
		})
	}
}
