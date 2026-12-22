package registration

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/party"
)

type e13aSubtype struct {
	code           string
	fields, scopes []string
}

func TestE13aOpeningAndResumingSubtypeRequirements(t *testing.T) {
	t.Parallel()
	for _, tc := range []e13aSubtype{
		{"trust", []string{"trustee", "beneficiary"}, nil},
		{"private_company", []string{"company_number", "financial_year_end"}, nil},
		{"embassy", []string{"accreditation_number"}, []string{"income_tax", "customs_duty", "vat_refund"}},
		{"statutory_charity", nil, []string{"income_tax"}},
		{"non_profit", nil, []string{"income_tax"}},
	} {
		e13aAssertDraftRequirements(t, tc)
	}
}

func e13aAssertDraftRequirements(t *testing.T, tc e13aSubtype) {
	t.Helper()
	s := newTestServer(t)
	rec := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts", createBody(t, "organisation", "full", map[string]any{"subtype": tc.code}), "")
	assertStatus(t, rec, http.StatusCreated)
	var response struct {
		Reference string
		Schema    struct {
			Required []string `json:"required_fields"`
			Scopes   []string `json:"exemption_scopes"`
		}
	}
	for i := range 2 {
		if i == 1 {
			rec = s.request(t, tokenOwner, http.MethodGet, "/api/v1/parties/drafts/"+response.Reference, "", "")
			assertStatus(t, rec, http.StatusOK)
			response.Schema.Required = nil
			response.Schema.Scopes = nil
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		for _, field := range []string{"trustee", "beneficiary", "company_number", "financial_year_end", "accreditation_number"} {
			if slices.Contains(response.Schema.Required, "/profile/"+field) != slices.Contains(tc.fields, field) {
				t.Errorf("%s: wrong requirement for %s in %+v", tc.code, field, response.Schema)
			}
		}
		if !slices.Equal(response.Schema.Scopes, tc.scopes) {
			t.Errorf("%s scopes = %v", tc.code, response.Schema.Scopes)
		}
	}
}

func TestE13aNationalityDocumentAndArrivalRules(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	for _, tc := range []struct{ code, nation, kind, pointer, detail string }{
		{"resident_individual", "HOME", "passport", "/profile/identity/document_kind", "resident_individual.HOME"},
		{"diplomat", "AWAY", "card", "/profile/identity/document_kind", "diplomat.AWAY"},
		{"resident_individual", "AWAY", "passport", "/profile/arrival_date", "birth date"},
	} {
		p := validIndividual()
		p["subtype"], p["nationality"] = tc.code, tc.nation
		if tc.kind == "passport" {
			p["identity"] = map[string]any{"document_kind": "passport", "issuing_country": tc.nation, "document_number": "AB123456", "document_expiry": "2030-01-01"}
		}
		if tc.pointer == "/profile/arrival_date" {
			p["arrival_date"] = "1989-12-31"
		}
		rec := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts", createBody(t, "individual", "full", p), "")
		assertStatus(t, rec, http.StatusUnprocessableEntity)
		issue, ok := findIssue(decodeProblem(t, rec).Errors, tc.pointer)
		if !ok || !strings.Contains(issue.Detail, tc.detail) {
			t.Errorf("expected %s: %s", tc.detail, rec.Body.String())
		}
	}
}

func TestE13aRequiredSubtypePreventsReservation(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	s.pack.RequireSubtype["individual"] = true
	draft := createDraft(t, s, tokenOwner, "individual", "full", validIndividual())
	if !draft.Schema.SubtypeRequired || !slices.Contains(draft.Schema.RequiredFields, "/profile/subtype") {
		t.Fatal(draft.Schema)
	}
	rec := submitDraft(t, s, tokenOwner, draft.Reference, 1, "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, rec).Errors, "/profile/subtype"); !ok || issue.Reason != "missing" {
		t.Fatal(rec.Body.String())
	}
	if n := scalarInt(t, s.store, "SELECT count(*) FROM identity_record WHERE application=$1", draft.Reference); n != 0 {
		t.Fatalf("reserved %d identities", n)
	}
}

func TestE13aImmutableSubtypesRequireFreshRegistration(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	for _, code := range []string{"mission", "diplomat", "trust", "public_body", "international_organisation", "embassy"} {
		base := party.Profile{Subtype: &code}
		for _, target := range []string{"private_company", "resident_individual"} {
			proposed := party.Profile{Subtype: &target}
			err := s.svc.validateLegalFormChange(t.Context(), nil, "", base, proposed)
			var prohibited *ProhibitedLegalFormTransitionError
			if !errors.As(err, &prohibited) || !strings.Contains(err.Error(), "closure and fresh registration") {
				t.Errorf("%s -> %s: %v", code, target, err)
			}
		}
	}
}

func TestE13aTrustSubmissionWithoutCompanyVerification(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	p := e12aTrustProfile()
	p["ownership"] = trustDeclarations()
	p["trustee"], p["beneficiary"] = "Example trustee", "Example beneficiary"
	draft := createDraft(t, s, tokenOwner, "organisation", "full", p)
	rec := submitDraft(t, s, tokenOwner, draft.Reference, 1, "")
	assertStatus(t, rec, http.StatusOK)
	assertVerification(t, s, decodeApp(t, rec), StateSubmitted, inapplicable, inapplicable, passed)
}
