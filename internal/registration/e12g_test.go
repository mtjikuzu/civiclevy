package registration

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestE12gMarriedSubmissionMissingSpouseName(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	p := validIndividual()
	p["marital_status"] = "married"
	draft := createDraft(t, s, tokenOwner, "individual", "full", p)
	rec := submitDraft(t, s, tokenOwner, draft.Reference, 1, "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, rec).Errors, "/profile/spouse_name"); !ok || issue.Reason != "missing" {
		t.Fatal(rec.Body.String())
	}
}

func TestE12gUnissuedSpouseTINDoesNotDiscloseOtherParties(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	tin, _, err := s.pack.TINRule().Issue(42)
	if err != nil {
		t.Fatal(err)
	}
	org := e7bApproveOrganisation(t, s, withAddress(validOrganisation(), "1 Company Road"))
	for _, value := range []string{tin, org.Taxpayer.TIN, "not-a-tin"} {
		p := validIndividual()
		p["spouse_tin"] = value
		rec := s.request(t, tokenOther, http.MethodPost, "/api/v1/parties/drafts", createBody(t, "individual", "full", p), "")
		assertStatus(t, rec, http.StatusUnprocessableEntity)
		issue, ok := findIssue(decodeProblem(t, rec).Errors, "/profile/spouse_tin")
		if !ok || issue.Reason != "invalid_tin" || issue.Detail != "provide a valid individual TIN" || strings.Contains(rec.Body.String(), value) || strings.Contains(rec.Body.String(), org.Party) {
			t.Fatal(rec.Body.String())
		}
	}
}

func TestE12gIssuedIndividualSpouseSurvivesInvalidRevisions(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	spouse := approveIndividual(t, s)
	p := individualWith("000000002", "Jamie", "Example")
	p["marital_status"] = "married"
	p["spouse_name"] = "Declared Name"
	p["spouse_tin"] = spouse.Taxpayer.TIN
	draft := createDraft(t, s, tokenOther, "individual", "full", p)
	tin, _, err := s.pack.TINRule().Issue(42)
	if err != nil {
		t.Fatal(err)
	}
	p["spouse_tin"] = tin
	body := mustJSON(t, map[string]any{"revision": 1, "profile": p})
	for _, rec := range []*httptest.ResponseRecorder{
		s.request(t, tokenOther, http.MethodPut, "/api/v1/parties/drafts/"+draft.Reference, body, ""),
		s.request(t, tokenOther, http.MethodPost, revisePath(draft.Reference), body, ""),
	} {
		assertStatus(t, rec, http.StatusUnprocessableEntity)
		if _, ok := findIssue(decodeProblem(t, rec).Errors, "/profile/spouse_tin"); !ok {
			t.Fatal(rec.Body.String())
		}
	}
	rec := submitDraft(t, s, tokenOther, draft.Reference, 1, "")
	assertStatus(t, rec, http.StatusOK)
	saved := decodeApp(t, rec).Profile
	if *saved.MaritalStatus != "married" || *saved.SpouseName != "Declared Name" || *saved.SpouseTIN != spouse.Taxpayer.TIN || strings.Contains(rec.Body.String(), "Lovelace") {
		t.Fatal(rec.Body.String())
	}
}

func TestE12gRefusesUnknownStatusAndOrganisationFields(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	for _, kind := range []string{"individual", "organisation"} {
		p := map[string]any{"marital_status": "unknown", "spouse_name": "Name", "spouse_tin": "invalid"}
		rec := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts", createBody(t, kind, "full", p), "")
		assertStatus(t, rec, http.StatusUnprocessableEntity)
		issues := decodeProblem(t, rec).Errors
		if issue, ok := findIssue(issues, "/profile/marital_status"); !ok || (kind == "individual" && issue.Reason != "unknown_code") {
			t.Fatal(rec.Body.String())
		}
		if kind == "organisation" && len(issues) != 3 {
			t.Fatal(rec.Body.String())
		}
	}
}
