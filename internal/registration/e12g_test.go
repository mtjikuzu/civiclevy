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
	requireRefusalRecorded(t, s, "principal-owner", draft.Reference, "validation_failed", 1)
	requireRows(t, s, "application state", 1, `SELECT count(*) FROM party_application WHERE reference=$1 AND state='draft'`, draft.Reference)
	requireRows(t, s, "submission history", 0, `SELECT count(*) FROM history_record WHERE target=$1 AND action='application_submitted'`, draft.Reference)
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
	// Each refusal is recorded against the applicant only. The other party named
	// by the issued organisation TIN is never an audit or history target.
	requireRows(t, s, "refusal audit rows", 3, `SELECT count(*) FROM audit_record WHERE action='refusal' AND outcome='failed' AND actor='principal-other' AND reason='validation_failed'`)
	requireRows(t, s, "refusal history rows", 3, `SELECT count(*) FROM history_record WHERE action='refusal' AND actor='principal-other' AND reason='validation_failed'`)
	requireRows(t, s, "rows naming the other party", 0, `SELECT count(*) FROM audit_record WHERE target=$1 AND action='refusal'`, org.Party)
	requireRows(t, s, "stored applications", 0, `SELECT count(*) FROM party_application WHERE state<>'completed'`)
	requireRows(t, s, "draft history", 0, `SELECT count(*) FROM history_record WHERE action='draft_created' AND actor='principal-other'`)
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
	// The two refused revisions left no new stored revision, and the one
	// submission is in history.
	requireRows(t, s, "stored revisions", 1, `SELECT count(*) FROM party_application_version WHERE application=$1`, draft.Reference)
	requireRefusalRecorded(t, s, "principal-other", draft.Reference, "validation_failed", 2)
	requireRows(t, s, "submission history", 1, `SELECT count(*) FROM history_record WHERE target=$1 AND action='application_submitted'`, draft.Reference)
	if *saved.MaritalStatus != "married" || *saved.SpouseName != "Declared Name" || *saved.SpouseTIN != spouse.Taxpayer.TIN || strings.Contains(rec.Body.String(), "Lovelace") {
		t.Fatal(rec.Body.String())
	}
}
