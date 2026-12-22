package party

import (
	"net/http"
	"testing"
)

func TestE12gDraftCompletenessAndRefusedSpouseRevision(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	p := validIndividual()
	p["marital_status"] = "married"
	draft := createDraft(t, s, tokenOwner, kindIndividual, purposeFull, p)
	path := "/api/v1/parties/drafts/" + draft.Reference
	tin, _, err := s.svc.pack.TINRule().Issue(42)
	if err != nil {
		t.Fatal(err)
	}
	p["spouse_tin"] = tin
	p["spouse_name"] = "Jamie Example"
	rec := s.request(t, tokenOwner, http.MethodPut, path, reviseBody(t, 1, p), "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	if _, ok := findIssue(decodeProblem(t, rec).Errors, pointerSpouseTIN); !ok {
		t.Fatal(rec.Body.String())
	}
	check := s.request(t, tokenOwner, http.MethodGet, path+"/completeness", "", "")
	assertStatus(t, check, http.StatusOK)
	result := decodeCompleteness(t, check)
	if _, ok := findFieldIssue(result.Missing, pointerSpouseName); !ok || result.Revision != 1 || result.Complete {
		t.Fatal(check.Body.String())
	}
	rec = s.request(t, tokenOther, http.MethodPost, "/api/v1/parties/drafts", createBody(t, kindIndividual, purposeFull, p), "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	if _, ok := findIssue(decodeProblem(t, rec).Errors, pointerSpouseTIN); !ok {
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
