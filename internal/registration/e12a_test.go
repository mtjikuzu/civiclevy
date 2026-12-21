package registration

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/party"
)

func findPartyIssue(issues []party.FieldIssue, pointer string) (party.FieldIssue, bool) {
	for _, issue := range issues {
		if issue.Pointer == pointer {
			return issue, true
		}
	}
	return party.FieldIssue{}, false
}

func e12aTrustProfile() map[string]any {
	profile := validOrganisation()
	profile["legal_form"] = "trust"
	delete(profile, "ownership")
	profile["subtype"] = "trust"
	delete(profile, "company_number")
	return profile
}

func e12aCompanyProfile(legalForm, subtype string) map[string]any {
	profile := validOrganisation()
	profile["legal_form"] = legalForm
	profile["subtype"] = subtype
	profile["financial_year_end"] = "02-28"
	return profile
}

// TestE12aCase1TrustMissingRoles checks the submission problem for a trust
// draft without a trustee or beneficiary and proves no company number is
// requested.
func TestE12aCase1TrustMissingRoles(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	draft := createDraft(t, s, tokenOwner, "organisation", "full", e12aTrustProfile())
	rec := submitDraft(t, s, tokenOwner, draft.Reference, 1, "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	problem := decodeProblem(t, rec)
	for _, pointer := range []string{"/profile/trustee", "/profile/beneficiary"} {
		issue, ok := findIssue(problem.Errors, pointer)
		if !ok || issue.Reason != "missing" {
			t.Fatalf("trust submission errors = %+v, want missing %s", problem.Errors, pointer)
		}
	}
	if _, ok := findIssue(problem.Errors, "/profile/company_number"); ok {
		t.Fatalf("trust submission requested company number: %+v", problem.Errors)
	}
	// Refusal leaves the draft state and profile unchanged on a fresh read.
	if got := scalarString(t, s.store,
		`SELECT state FROM party_application WHERE reference = $1`, draft.Reference); got != StateDraft {
		t.Fatalf("trust state after refusal = %q, want draft", got)
	}
	if got := scalarString(t, s.store,
		`SELECT profile->>'subtype' FROM party_application_version WHERE application = $1 AND revision = 1`,
		draft.Reference); got != "trust" {
		t.Fatalf("stored trust subtype = %q, want trust", got)
	}
}

// TestE12aCase2CompanySubtypeAndLegalFormSurviveFreshRead covers private and
// public companies missing company number and year end, then supplied,
// validated, submitted and freshly read.
func TestE12aCase2CompanySubtypeSurvivesFreshRead(t *testing.T) {
	t.Parallel()
	cases := []e12aCompanyCase{
		{name: "priv", legalForm: "private_company", subtype: "private_company", iso20275: "GQVQ"},
		{name: "pub", legalForm: "public_company", subtype: "public_company", iso20275: "XE4Z"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runE12aCompanyCase(t, tc)
		})
	}
}

type e12aCompanyCase struct {
	name      string
	legalForm string
	subtype   string
	iso20275  string
}

func runE12aCompanyCase(t *testing.T, tc e12aCompanyCase) {
	t.Helper()
	s := newTestServer(t)
	profile := e12aCompanyProfile(tc.legalForm, tc.subtype)
	delete(profile, "company_number")
	delete(profile, "financial_year_end")
	draft := createDraft(t, s, tokenOwner, "organisation", "full", profile)
	assertE12aCompanyCompleteness(t, s, draft.Reference)

	profile["company_number"] = "00001234"
	profile["financial_year_end"] = "02-28"
	revise := s.request(t, tokenOwner, http.MethodPut, "/api/v1/parties/drafts/"+draft.Reference,
		mustJSON(t, map[string]any{"revision": 1, "profile": profile}), "")
	assertStatus(t, revise, http.StatusOK)
	submit := submitDraft(t, s, tokenOwner, draft.Reference, 2, "")
	assertStatus(t, submit, http.StatusOK)

	fresh := s.request(t, tokenOwner, http.MethodGet, "/api/v1/registrations/"+draft.Reference, "", "")
	assertStatus(t, fresh, http.StatusOK)
	assertE12aFreshRead(t, decodeApp(t, fresh), tc)
	assertE12aStoredProfile(t, s, draft.Reference, tc)
	assertE12aCompanyISOCode(t, s, tc)
}

func assertE12aCompanyCompleteness(t *testing.T, s *testServer, reference string) {
	t.Helper()
	completeness := s.request(t, tokenOwner, http.MethodGet,
		"/api/v1/parties/drafts/"+reference+"/completeness", "", "")
	assertStatus(t, completeness, http.StatusOK)
	var result party.CompletenessResult
	if err := json.Unmarshal(completeness.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode completeness: %v", err)
	}
	for _, pointer := range []string{"/profile/company_number", "/profile/financial_year_end"} {
		if issue, ok := findPartyIssue(result.Missing, pointer); !ok || issue.Reason != "missing" {
			t.Fatalf("completeness missing %s: %+v", pointer, result.Missing)
		}
	}
}

func assertE12aFreshRead(t *testing.T, app Application, tc e12aCompanyCase) {
	t.Helper()
	if app.Profile.Subtype == nil || *app.Profile.Subtype != tc.subtype {
		t.Fatalf("fresh read subtype = %v, want %s", app.Profile.Subtype, tc.subtype)
	}
	if app.Profile.LegalForm == nil || *app.Profile.LegalForm != tc.legalForm {
		t.Fatalf("fresh read legal form = %v, want %s", app.Profile.LegalForm, tc.legalForm)
	}
	if app.Profile.CompanyNumber == nil || *app.Profile.CompanyNumber != "00001234" {
		t.Fatalf("fresh read company number = %v, want 00001234", app.Profile.CompanyNumber)
	}
	if app.Profile.FinancialYearEnd == nil || *app.Profile.FinancialYearEnd != "02-28" {
		t.Fatalf("fresh read year end = %v, want 02-28", app.Profile.FinancialYearEnd)
	}
}

func assertE12aStoredProfile(t *testing.T, s *testServer, reference string, tc e12aCompanyCase) {
	t.Helper()
	if got := scalarString(t, s.store,
		`SELECT profile->>'subtype' FROM party_application_version WHERE application = $1 AND revision = 2`,
		reference); got != tc.subtype {
		t.Fatalf("stored subtype = %q, want %q", got, tc.subtype)
	}
	if got := scalarString(t, s.store,
		`SELECT profile->>'legal_form' FROM party_application_version WHERE application = $1 AND revision = 2`,
		reference); got != tc.legalForm {
		t.Fatalf("stored legal form = %q, want %q", got, tc.legalForm)
	}
}

func assertE12aCompanyISOCode(t *testing.T, s *testServer, tc e12aCompanyCase) {
	t.Helper()
	if iso, ok := s.pack.LegalFormISOCode(tc.legalForm); !ok || iso != tc.iso20275 {
		t.Fatalf("configured ISO 20275 code for %s = %q (%v), want %s", tc.legalForm, iso, ok, tc.iso20275)
	}
}
