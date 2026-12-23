package registration

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/party"
)

func TestE12fDigitsRefusedInPersonalNames(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	profile := validIndividual()
	profile["given_names"] = "Ad4"
	profile["family_name"] = "Love٢ace"
	rec := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts", createBody(t, "individual", "full", profile), "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	problem := decodeProblem(t, rec)
	for _, pointer := range []string{"/profile/given_names", "/profile/family_name"} {
		if issue, ok := findIssue(problem.Errors, pointer); !ok || issue.Reason != "invalid_characters" {
			t.Errorf("expected digit refusal at %s, got %+v", pointer, problem.Errors)
		}
	}
	requireRefusalRecorded(t, s, "principal-owner", "new-party-draft", "validation_failed", 1)
	requireRows(t, s, "stored applications", 0, `SELECT count(*) FROM party_application`)
	requireRows(t, s, "draft history", 0, `SELECT count(*) FROM history_record WHERE action='draft_created'`)
}

func TestE12fResidentAged15CanSaveButCannotSubmit(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	profile := validIndividual()
	profile["birth_date"] = "2010-12-16"
	profile["subtype"] = "resident_individual"
	profile["nationality"] = "HOME"
	draft := createDraft(t, s, tokenOwner, "individual", "full", profile)
	rec := submitDraft(t, s, tokenOwner, draft.Reference, 1, "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	problem := decodeProblem(t, rec)
	if issue, ok := findIssue(problem.Errors, "/profile/birth_date"); !ok || issue.Reason != "below_minimum_age" {
		t.Fatalf("expected minimum age refusal, got %+v", problem.Errors)
	}
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, draft.Reference); got != StateDraft {
		t.Fatalf("state after refusal = %s", got)
	}
	requireRefusalRecorded(t, s, "principal-owner", draft.Reference, "validation_failed", 1)
	requireRows(t, s, "submission history", 0, `SELECT count(*) FROM history_record WHERE target=$1 AND action='application_submitted'`, draft.Reference)
}

func TestE12fAge121WarnsWithoutBlockingDraft(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	profile := validIndividual()
	profile["birth_date"] = "1905-12-15"
	draft := createDraft(t, s, tokenOwner, "individual", "full", profile)
	if _, ok := findPartyIssue(draft.Warnings, "/profile/birth_date"); !ok {
		t.Errorf("draft warnings = %+v", draft.Warnings)
	}
	check := s.request(t, tokenOwner, http.MethodGet, "/api/v1/parties/drafts/"+draft.Reference+"/completeness", "", "")
	assertStatus(t, check, http.StatusOK)
	var result party.CompletenessResult
	if err := json.Unmarshal(check.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if _, ok := findPartyIssue(result.Warnings, "/profile/birth_date"); !ok || len(result.Invalid) != 0 {
		t.Errorf("completeness = %+v", result)
	}
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
	requireRows(t, s, "submission history", 1, `SELECT count(*) FROM history_record WHERE target=$1 AND action='application_submitted'`, draft.Reference)
	requireRows(t, s, "refusal audit rows", 0, `SELECT count(*) FROM audit_record WHERE action='refusal'`)
}
