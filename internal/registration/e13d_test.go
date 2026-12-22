package registration

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/duplicate"
)

const controllerPath = "/api/v1/registrations/controller-queue"

func TestE13dIndependentControllerSeesBothMatchingTaxpayers(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	for _, company := range []struct{ number, name, token string }{
		{"00004321", "Acme Trading Ltd", tokenOther},
		{"00005555", "Beta Services Ltd", tokenOwner},
	} {
		p := e8efOrganisation(company.number, company.name)
		p["contact"] = map[string]any{"email": company.number + "@example.test"}
		e8efApproveOrganisation(t, s, company.token, p)
	}
	p := validOrganisation()
	p["trading_names"] = []string{"Acme Trading Ltd", "Beta Services Ltd"}
	draft := createDraft(t, s, tokenOwner, "organisation", "full", p)
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
	get := func(token string) []Application {
		rec := s.request(t, token, http.MethodGet, controllerPath, "", "")
		assertStatus(t, rec, http.StatusOK)
		return decodeQueue(t, rec)
	}
	queue := get(tokenCheckerA)
	if len(queue) != 1 || queue[0].Reference != draft.Reference || len(queue[0].Candidates) != 2 {
		t.Fatalf("queue = %+v", queue)
	}
	assertActiveMatches(t, queue[0].Candidates)
	if len(get(tokenCheckerB)) != 0 {
		t.Fatal("other office saw case")
	}
	for _, token := range []string{tokenOwner, tokenSupervisor, tokenMakerA} {
		assertStatus(t, s.request(t, token, http.MethodGet, controllerPath, "", ""), http.StatusForbidden)
	}
	if _, err := s.store.Exec(t.Context(), "INSERT INTO party_application_contributor(application,principal) VALUES ($1,'principal-checker-a')", draft.Reference); err != nil {
		t.Fatal(err)
	}
	detail := s.request(t, tokenCheckerA, http.MethodGet, "/api/v1/registrations/"+draft.Reference, "", "")
	assertStatus(t, detail, http.StatusOK)
	if len(decodeApp(t, detail).Candidates) != 0 {
		t.Fatal("contributor saw comparison")
	}
	if len(get(tokenCheckerA)) != 0 {
		t.Fatal("contributor saw case")
	}
}

func TestE13dSupervisorAdvisoryComparisonDoesNotBlock(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	draft := submitAdvisoryBusiness(t, s)
	rec := s.request(t, tokenSupervisor, http.MethodGet, "/api/v1/registrations/"+draft.Reference, "", "")
	assertStatus(t, rec, http.StatusOK)
	cs := decodeApp(t, rec).Candidates
	if len(cs) != 1 || cs[0].Score != 90 || cs[0].Blocks() {
		t.Fatalf("advisory = %+v", cs)
	}
	f := cs[0].FieldScores
	if len(f) < 2 || f[len(f)-2].Score != 80 || f[len(f)-1].Score != 10 || f[len(f)-2].Highlight != "different" || f[len(f)-1].Highlight != "equal" || f[len(f)-2].ApplicationValue != "fox island" || f[len(f)-2].CandidateValue != "red island" {
		t.Fatalf("scores = %+v", f)
	}
}

func TestE13dSuspendedExactMatchStaysBlockedAndPrivate(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	p := withAddress(individualWith("000000001", "Ada", "Lovelace"), "1 Main St")
	winner := e2dApproveProfile(t, s, tokenOther, p)
	draft := createDraft(t, s, tokenOwner, "individual", "full", p)
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
	if _, err := s.store.Exec(t.Context(), "UPDATE taxpayer SET status='suspended' WHERE reference=$1", winner.TaxpayerRef); err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/registrations/" + draft.Reference
	t.Run("applicant draft history stays private", func(t *testing.T) {
		t.Parallel()
		rec := s.request(t, tokenOwner, http.MethodGet, "/api/v1/parties/drafts/"+draft.Reference, "", "")
		assertStatus(t, rec, http.StatusOK)
		if strings.Contains(rec.Body.String(), "candidate(s)") {
			t.Fatal("draft history revealed the number of matches")
		}
	})
	t.Run("applicant sees only generic hold", func(t *testing.T) {
		t.Parallel()
		rec := s.request(t, tokenOwner, http.MethodGet, path, "", "")
		assertStatus(t, rec, http.StatusOK)
		if !hasHold(decodeApp(t, rec), HoldPossibleMatch) {
			t.Fatal("missing generic hold")
		}
		for _, private := range []string{"candidates", "candidate(s)", "suspended", "reactivat", winner.Reference, winner.TaxpayerRef, winner.Party} {
			if strings.Contains(rec.Body.String(), private) {
				t.Fatalf("disclosed %s", private)
			}
		}
	})
	rec := s.request(t, tokenCheckerA, http.MethodGet, path, "", "")
	assertStatus(t, rec, http.StatusOK)
	cs := decodeApp(t, rec).Candidates
	if len(cs) != 1 || cs[0].RegistrationStatus != TaxpayerStatusSuspended || !strings.Contains(cs[0].NextStep, "reactivation") || cs[0].TaxpayerReference != winner.TaxpayerRef {
		t.Fatalf("missing suspended registration: %+v", cs)
	}
	assertExactComparison(t, cs[0].Comparison)
	supervisor := s.request(t, tokenSupervisor, http.MethodGet, path, "", "")
	assertStatus(t, supervisor, http.StatusOK)
	if len(decodeApp(t, supervisor).Candidates) != 0 {
		t.Fatal("supervisor saw blocking comparison")
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), approveBody(t, 1), ""), http.StatusConflict)
}

func TestE13dTerminalMatchesPointToHistory(t *testing.T) {
	t.Parallel()
	for _, status := range []string{TaxpayerStatusDeregistered, TaxpayerStatusDeceased, TaxpayerStatusMerged} {
		if !strings.Contains(registrationGuidance(status), "record and its history") {
			t.Errorf("missing history for %s", status)
		}
	}
}

func assertActiveMatches(t *testing.T, candidates []duplicate.Candidate) {
	t.Helper()
	for _, c := range candidates {
		if c.RegistrationStatus != TaxpayerStatusActive || !strings.Contains(c.NextStep, "already registered") || !slices.ContainsFunc(c.FieldScores, func(f duplicate.NameFieldScore) bool {
			return f.Highlight == "equal" && f.ApplicationValue == f.CandidateValue
		}) {
			t.Fatalf("missing active match or alias highlight: %+v", c)
		}
		if !c.Blocks() || c.Criterion != "name_equal" {
			t.Fatalf("candidate = %+v", c)
		}
	}
}

func assertExactComparison(t *testing.T, comparison []duplicate.ComparisonField) {
	t.Helper()
	for field, mark := range map[string]string{"document_number": "exact_conflict", "issuer": "exact_conflict", "document_kind": "exact_conflict", "birth_date": "equal", "official_name": "equal"} {
		if !slices.ContainsFunc(comparison, func(f duplicate.ComparisonField) bool {
			return f.Field == field && f.Highlight == mark && f.ApplicationValue != "" && f.ApplicationValue == f.CandidateValue
		}) {
			t.Fatalf("missing %s in %+v", field, comparison)
		}
	}
}
