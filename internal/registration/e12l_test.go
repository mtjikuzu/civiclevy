package registration

import (
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func districtServer(t *testing.T) *testServer {
	t.Helper()
	pack, err := countrypack.Default(clock.NewFixedClock(fixedInstant))
	if err != nil {
		t.Fatal(err)
	}
	pack.Districts[1].Code = "D2"
	pack.Routing.Rules[0].DistrictCode = "D2"
	return newTestServerWithPack(t, pack)
}

func TestE12lDistrictBeatsDefaultAndRecordsRule(t *testing.T) {
	t.Parallel()
	s := districtServer(t)
	profile := validIndividual()
	profile["addresses"].([]any)[0].(map[string]any)["district_code"] = "D2"
	draft := createDraft(t, s, tokenOwner, "individual", "full", profile)
	rec := submitDraft(t, s, tokenOwner, draft.Reference, 1, "")
	assertStatus(t, rec, http.StatusOK)
	assertSubmissionRoute(t, s, decodeApp(t, rec), "B", "10")
}

func TestE12lDeclaredLargeCompanyOverridesDistrict(t *testing.T) {
	t.Parallel()
	s := districtServer(t)
	s.pack.Routing.Rules[0].Office = "A"
	profile := validOrganisation()
	profile["addresses"].([]any)[0].(map[string]any)["district_code"] = "D2"
	profile["declared_size"] = "large"
	draft := createDraft(t, s, tokenOwner, "organisation", "full", profile)
	rec := submitDraft(t, s, tokenOwner, draft.Reference, 1, "")
	assertStatus(t, rec, http.StatusOK)
	assertSubmissionRoute(t, s, decodeApp(t, rec), "B", "large")
}

func TestE12lUnknownAssistedOfficeRefused(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	d := createDraft(t, s, tokenMakerA, "individual", "full", validIndividual())
	rec := s.request(t, tokenMakerA, http.MethodPost, submitPath(d.Reference), `{"revision":1,"office":"Z"}`, "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	if _, ok := findIssue(decodeProblem(t, rec).Errors, "/office"); !ok {
		t.Fatal("missing office issue")
	}
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference=$1`, d.Reference); got != StateDraft {
		t.Fatalf("state = %s", got)
	}
}

func assertSubmissionRoute(t *testing.T, s *testServer, app Application, office, rule string) {
	t.Helper()
	var stored, history, id string
	err := s.store.QueryRow(t.Context(), `SELECT a.office,h.office,h.metadata->>'routing_rule_id'
 FROM party_application a JOIN history_record h ON h.target=a.reference
 WHERE a.reference=$1 AND h.action=$2`, app.Reference, ActionSubmitted).Scan(&stored, &history, &id)
	if err != nil || app.Office != office || stored != office || history != office || id != rule {
		t.Fatalf("response %q stored %q history %q rule %q err %v", app.Office, stored, history, id, err)
	}
}

func TestE12lAssistedSubmissionOfficeSurvivesDecisionElsewhere(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	d := createDraft(t, s, tokenMakerA, "individual", "full", validIndividual())
	rec := s.request(t, tokenMakerA, http.MethodPost, submitPath(d.Reference), `{"revision":1,"office":"B"}`, "")
	assertStatus(t, rec, http.StatusOK)
	assertSubmissionRoute(t, s, decodeApp(t, rec), "B", "assisted")
	decision := s.request(t, tokenCheckerB, http.MethodPost, rejectPath(d.Reference), actionBody(t, 1, "identity needs correction"), "")
	assertStatus(t, decision, http.StatusOK)
	got := scalarString(t, s.store, `SELECT submitted.metadata->>'submission_office' || '/' || decided.office
 FROM history_record submitted JOIN history_record decided ON submitted.target=decided.target
 WHERE submitted.target=$1 AND submitted.action=$2 AND decided.action=$3`, d.Reference, ActionSubmitted, ActionRejected)
	if got != "A/B" {
		t.Fatalf("submission/decision offices = %s", got)
	}
}

func TestE12lSelfServiceCannotChooseOffice(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	d := createDraft(t, s, tokenOwner, "individual", "full", validIndividual())
	rec := s.request(t, tokenOwner, http.MethodPost, submitPath(d.Reference), `{"revision":1,"office":"B"}`, "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, rec).Errors, "/office"); !ok || issue.Reason != reasonNotAllowed {
		t.Fatalf("office issue = %+v", issue)
	}
}

func TestE12lInvalidRoutingInputs(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	profile := validIndividual()
	profile["declared_size"] = "unknown"
	profile["addresses"].([]any)[0].(map[string]any)["district_code"] = "unknown"
	rec := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts", createBody(t, "individual", "full", profile), "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	problem := decodeProblem(t, rec)
	for _, pointer := range []string{"/profile/addresses/0/district_code", "/profile/declared_size"} {
		if _, ok := findIssue(problem.Errors, pointer); !ok {
			t.Fatalf("missing %s in %+v", pointer, problem.Errors)
		}
	}
}

func TestE12lResubmissionKeepsFirstOffice(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	profile := validIndividual()
	d := createDraft(t, s, tokenOwner, "individual", "full", profile)
	assertStatus(t, submitDraft(t, s, tokenOwner, d.Reference, 1, ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, returnPath(d.Reference), actionBody(t, 1, "correct address"), ""), http.StatusOK)
	profile["addresses"].([]any)[0].(map[string]any)["district_code"] = "DIST-B"
	body := mustJSON(t, map[string]any{"revision": 1, "profile": profile})
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, revisePath(d.Reference), body, ""), http.StatusOK)
	rec := submitDraft(t, s, tokenOwner, d.Reference, 2, "")
	assertStatus(t, rec, http.StatusOK)
	if got := decodeApp(t, rec).Office; got != "A" {
		t.Fatalf("resubmission office = %q", got)
	}
}
