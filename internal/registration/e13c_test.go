package registration

import (
	"net/http"
	"slices"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/duplicate"
)

func reviewedMatch(t *testing.T, s *testServer, ref string) duplicate.Candidate {
	t.Helper()
	rec := s.request(t, tokenCheckerA, http.MethodGet, "/api/v1/registrations/"+ref, "", "")
	assertStatus(t, rec, http.StatusOK)
	candidates := decodeApp(t, rec).Candidates
	if len(candidates) != 1 {
		t.Fatalf("expected one comparison, got %+v", candidates)
	}
	return candidates[0]
}

func TestE13cBirthDateAndGenderRaiseSimilarNamesToBlockingHold(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	first := individualWith("000000011", "Katherine", "Johnson")
	second := individualWith("000000022", "Kathoxine", "Johnson")
	first["gender"], second["gender"] = "female", "female"
	s.addCivilRecord("000000022", "Kathoxine Johnson")
	existing := createDraft(t, s, tokenOther, "individual", "full", first)
	assertStatus(t, submitDraft(t, s, tokenOther, existing.Reference, 1, ""), http.StatusOK)
	draft := createDraft(t, s, tokenOwner, "individual", "full", second)
	rec := submitDraft(t, s, tokenOwner, draft.Reference, 1, "")
	assertStatus(t, rec, http.StatusOK)
	app := decodeApp(t, rec)
	if app.State != StateHeld || len(app.Holds) != 1 || app.Holds[0] != HoldPossibleMatch || len(app.Candidates) != 0 {
		t.Fatalf("applicant response = %+v", app)
	}
	c := reviewedMatch(t, s, draft.Reference)
	f := c.FieldScores
	if c.Score != 95 || !c.Blocks() || len(f) != 3 || f[0].Score != 90 || f[1].Field != "birth_date" || f[1].Score != 3 || f[2].Field != "gender" || f[2].Score != 2 {
		t.Fatalf("blocking comparison = %+v", c)
	}
	// The hold stores all three contributions on the candidate row and is recorded as a held transition.
	var score, contributions int
	var band string
	if err := s.store.QueryRow(t.Context(), `SELECT score, match_band, jsonb_array_length(field_scores) FROM review_candidate WHERE application = $1`, draft.Reference).Scan(&score, &band, &contributions); err != nil {
		t.Fatal(err)
	}
	if score != 95 || band != "blocking" || contributions != 3 {
		t.Fatalf("stored candidate score=%d band=%q contributions=%d", score, band, contributions)
	}
	wantRows(t, "application_held history", historyRows(t, s, draft.Reference, "application_held"), 1)
	wantRows(t, "application_held outbox", outboxRows(t, s, draft.Reference, "io.civiclevy.registry.application_held"), 1)
}

func TestE13cBusinessAliasAndTradeNumberScore90AndAllowApproval(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	draft := submitAdvisoryBusiness(t, s)
	c := reviewedMatch(t, s, draft.Reference)
	f := c.FieldScores
	if c.Score != 90 || c.MatchBand != duplicate.MatchBandAdvisory || len(f) < 2 || f[len(f)-2].Field != "trading_names/1:trading_names/1" || f[len(f)-2].Score != 80 || f[len(f)-1].Field != "trade_number" || f[len(f)-1].Score != 10 {
		t.Fatalf("advisory comparison = %+v", c)
	}
	approved := s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, approved, http.StatusOK)
	if decodeApp(t, approved).State != StateCompleted {
		t.Fatal("advisory prevented completion")
	}
	// Both scores are stored, the band is advisory, and no hold was ever recorded.
	var score int
	var band string
	var tradeScore int
	if err := s.store.QueryRow(t.Context(), `SELECT score, match_band, (SELECT (e->>'score')::int FROM jsonb_array_elements(field_scores) e WHERE e->>'field' = 'trade_number')
		FROM review_candidate WHERE application = $1`, draft.Reference).Scan(&score, &band, &tradeScore); err != nil {
		t.Fatal(err)
	}
	if score != 90 || band != "advisory" || tradeScore != 10 {
		t.Fatalf("stored candidate score=%d band=%q trade=%d", score, band, tradeScore)
	}
	wantRows(t, "application_held history", historyRows(t, s, draft.Reference, "application_held"), 0)
	wantRows(t, "application_approved history", historyRows(t, s, draft.Reference, "application_approved"), 1)
	wantRows(t, "registration_completed history", historyRows(t, s, draft.Reference, "registration_completed"), 1)
}

func TestE13cScreenApprovedAliasAmendment(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	profile := e2gCompanyProfile("6201", "02-28", "1 Main St")
	e2gApproveCompany(t, s, profile)
	profile["trading_names"] = []string{"Sun Market"}
	amendment := e2gCompanyAmendment(t, s, profile)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment), reviewApproveBody(t, 1), ""), http.StatusOK)
	next := e8efOrganisation("00004321", "Acorn Ltd")
	next["contact"] = map[string]any{"email": "acorn@example.test"}
	next["trading_name"] = "Sun Market"
	draft := createDraft(t, s, tokenOther, "organisation", "full", next)
	assertStatus(t, submitDraft(t, s, tokenOther, draft.Reference, 1, ""), http.StatusOK)
	c := reviewedMatch(t, s, draft.Reference)
	if c.Score != 100 || !c.Blocks() || !slices.ContainsFunc(c.Comparison, func(f duplicate.ComparisonField) bool { return f.CandidateValue == "Sun M." }) {
		t.Fatalf("approved alias match = %+v", c)
	}
}

func submitAdvisoryBusiness(t *testing.T, s *testServer) Application {
	t.Helper()
	first := e8efOrganisation("00004321", "Acorn Ltd")
	first["trading_names"] = []string{"Tree Shop", "Red Island"}
	first["trade_number"] = "TR-123"
	first["contact"] = map[string]any{"email": "acorn@example.test"}
	e8efApproveOrganisation(t, s, tokenOther, first)
	second := validOrganisation()
	second["trading_names"] = []string{"North", "Fox Island"}
	second["trade_number"] = "tr123"
	draft := createDraft(t, s, tokenOwner, "organisation", "full", second)
	rec := submitDraft(t, s, tokenOwner, draft.Reference, 1, "")
	assertStatus(t, rec, http.StatusOK)
	return decodeApp(t, rec)
}
