package party

import (
	"net/http"
	"strings"
	"testing"
)

func individualIdentity(p map[string]any) map[string]any {
	return p["identity"].(map[string]any)
}

func individualContact(p map[string]any) map[string]any {
	return p["contact"].(map[string]any)
}

func firstAddress(p map[string]any) map[string]any {
	return p["addresses"].([]any)[0].(map[string]any)
}

func TestProfileValidationCases(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	cases := individualValidationCases()
	cases = append(cases, organisationValidationCases()...)
	for _, tc := range cases {
		assertValidationCase(t, s, tc)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party_application`); got != 0 {
		t.Fatalf("invalid submissions created %d applications", got)
	}
	if scalarInt(t, s.store, `SELECT count(*) FROM audit_record WHERE action = 'refusal'`) == 0 {
		t.Fatal("validation refusals were not audited")
	}
}

func assertValidationCase(t *testing.T, s *testServer, tc validationCase) {
	t.Helper()
	kind := tc.kind
	if kind == "" {
		kind = "individual"
	}
	purpose := tc.purpose
	if purpose == "" {
		purpose = "full"
	}
	profile := validIndividual()
	if kind == "organisation" {
		profile = validOrganisation()
	}
	tc.mutate(profile)
	rec := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts",
		createBody(t, kind, purpose, profile), "")
	if rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("case %q: status = %d, want 422; body=%s", tc.name, rec.Code, rec.Body.String())
		return
	}
	if rec.Header().Get("Content-Type") != "application/problem+json" {
		t.Errorf("case %q: Content-Type = %q, want problem JSON", tc.name, rec.Header().Get("Content-Type"))
	}
	problem := decodeProblem(t, rec)
	issue, ok := findIssue(problem.Errors, tc.pointer)
	if !ok {
		t.Errorf("case %q: pointer %q missing from errors %+v", tc.name, tc.pointer, problem.Errors)
		return
	}
	if tc.reason != "" && issue.Reason != tc.reason {
		t.Errorf("case %q: reason = %q, want %q", tc.name, issue.Reason, tc.reason)
	}
}

type validationCase struct {
	name    string
	kind    string
	purpose string
	mutate  func(map[string]any)
	pointer string
	reason  string
}

func individualValidationCases() []validationCase {
	tooLong := strings.Repeat("a", 161)
	evidenceTooLong := strings.Repeat("A", 161)
	return []validationCase{
		{name: "unknown gender", mutate: func(p map[string]any) { p["gender"] = "unlisted" }, pointer: pointerGender, reason: "unknown_code"},
		{name: "trade number on individual", mutate: func(p map[string]any) { p["trade_number"] = "XYZ" }, pointer: pointerTradeNumber, reason: "not_allowed"},
		{name: "gender on organisation", kind: "organisation", mutate: func(p map[string]any) { p["gender"] = "female" }, pointer: pointerGender, reason: "not_allowed"},
		{name: "invalid trade number", kind: "organisation", mutate: func(p map[string]any) { p["trade_number"] = "A#B" }, pointer: pointerTradeNumber, reason: "invalid_format"},
		{name: "given names blank", mutate: func(p map[string]any) { p["given_names"] = "   " }, pointer: "/profile/given_names", reason: "blank"},
		{name: "given names control", mutate: func(p map[string]any) { p["given_names"] = "Ada\n" }, pointer: "/profile/given_names", reason: "invalid_characters"},
		{name: "given names too long", mutate: func(p map[string]any) { p["given_names"] = tooLong }, pointer: "/profile/given_names", reason: "too_long"},
		{name: "family name blank", mutate: func(p map[string]any) { p["family_name"] = "" }, pointer: "/profile/family_name", reason: "blank"},
		{name: "birth invalid date", mutate: func(p map[string]any) { p["birth_date"] = "1990-02-30" }, pointer: "/profile/birth_date", reason: "invalid_date"},
		{name: "birth wrong shape", mutate: func(p map[string]any) { p["birth_date"] = "1990-1-1" }, pointer: "/profile/birth_date", reason: "invalid_date"},
		{name: "birth future", mutate: func(p map[string]any) { p["birth_date"] = "2030-01-01" }, pointer: "/profile/birth_date", reason: "future_date"},
		{name: "nationality unknown", mutate: func(p map[string]any) { p["nationality"] = "ZZ" }, pointer: "/profile/nationality", reason: "unknown_code"},
		{name: "nationality blank", mutate: func(p map[string]any) { p["nationality"] = "" }, pointer: "/profile/nationality", reason: "blank"},
		{name: "residence status unknown", mutate: func(p map[string]any) { p["residence_status"] = "visitor" }, pointer: "/profile/residence_status", reason: "unknown_code"},
		{name: "residence status blank", mutate: func(p map[string]any) { p["residence_status"] = "" }, pointer: "/profile/residence_status", reason: "blank"},
		{name: "residence country unknown", mutate: func(p map[string]any) { p["residence_country"] = "ZZ" }, pointer: "/profile/residence_country", reason: "unknown_code"},
		{name: "resident away", mutate: func(p map[string]any) { p["residence_country"] = "AWAY" }, pointer: "/profile/residence_country", reason: "invalid_residence"},
		{name: "nonresident home", mutate: func(p map[string]any) {
			p["residence_status"] = "non_resident"
			p["residence_country"] = "HOME"
		}, pointer: "/profile/residence_country", reason: "invalid_residence"},
		{name: "identity kind unknown", mutate: func(p map[string]any) { individualIdentity(p)["document_kind"] = "licence" }, pointer: "/profile/identity/document_kind", reason: "unknown_code"},
		{name: "identity kind blank", mutate: func(p map[string]any) { individualIdentity(p)["document_kind"] = "" }, pointer: "/profile/identity/document_kind", reason: "blank"},
		{name: "issuing country unknown", mutate: func(p map[string]any) { individualIdentity(p)["issuing_country"] = "ZZ" }, pointer: "/profile/identity/issuing_country", reason: "unknown_code"},
		{name: "issuing country not allowed", mutate: func(p map[string]any) { individualIdentity(p)["issuing_country"] = "AWAY" }, pointer: "/profile/identity/issuing_country", reason: "not_allowed"},
		{name: "issuing country blank", mutate: func(p map[string]any) { individualIdentity(p)["issuing_country"] = "" }, pointer: "/profile/identity/issuing_country", reason: "blank"},
		{name: "nonresident card rejected", mutate: func(p map[string]any) {
			p["residence_status"] = "non_resident"
			p["residence_country"] = "AWAY"
		}, pointer: "/profile/identity/document_kind", reason: "not_allowed"},
		{name: "document number invalid character", mutate: func(p map[string]any) { individualIdentity(p)["document_number"] = "123/456" }, pointer: "/profile/identity/document_number", reason: "invalid_format"},
		{name: "document number malformed card", mutate: func(p map[string]any) { individualIdentity(p)["document_number"] = "12345" }, pointer: "/profile/identity/document_number", reason: "invalid_format"},
		{name: "document number blank", mutate: func(p map[string]any) { individualIdentity(p)["document_number"] = " " }, pointer: "/profile/identity/document_number", reason: "blank"},
		{name: "card expiry not allowed", mutate: func(p map[string]any) { individualIdentity(p)["document_expiry"] = "2028-01-01" }, pointer: "/profile/identity/document_expiry", reason: "not_allowed"},
		{name: "passport expiry invalid", mutate: func(p map[string]any) {
			id := individualIdentity(p)
			id["document_kind"] = "passport"
			id["document_number"] = "AB123456"
			id["document_expiry"] = "2028-02-30"
		}, pointer: "/profile/identity/document_expiry", reason: "invalid_date"},
		{name: "passport expired", mutate: func(p map[string]any) {
			id := individualIdentity(p)
			id["document_kind"] = "passport"
			id["document_number"] = "AB123456"
			id["document_expiry"] = "2020-01-01"
		}, pointer: "/profile/identity/document_expiry", reason: "expired"},
		{name: "evidence short", mutate: func(p map[string]any) { p["evidence"] = map[string]any{"reference": "SHORT"} }, pointer: "/profile/evidence/reference", reason: "invalid_format"},
		{name: "evidence non-alnum", mutate: func(p map[string]any) { p["evidence"] = map[string]any{"reference": "PROOF-123"} }, pointer: "/profile/evidence/reference", reason: "invalid_format"},
		{name: "evidence blank", mutate: func(p map[string]any) { p["evidence"] = map[string]any{"reference": ""} }, pointer: "/profile/evidence/reference", reason: "blank"},
		{name: "evidence too long", mutate: func(p map[string]any) { p["evidence"] = map[string]any{"reference": evidenceTooLong} }, pointer: "/profile/evidence/reference", reason: "too_long"},
		{name: "address use unknown", mutate: func(p map[string]any) { firstAddress(p)["use"] = "billing" }, pointer: "/profile/addresses/0/use", reason: "unknown_code"},
		{name: "address use blank", mutate: func(p map[string]any) { firstAddress(p)["use"] = "" }, pointer: "/profile/addresses/0/use", reason: "blank"},
		{name: "address duplicate use", mutate: func(p map[string]any) {
			second := map[string]any{"use": "physical", "first_line": "2 Main", "locality": "Town", "region": "NORTH", "postal_code": "12345", "country": "HOME"}
			p["addresses"] = append(p["addresses"].([]any), second)
		}, pointer: "/profile/addresses/1/use", reason: "duplicate"},
		{name: "address first line blank", mutate: func(p map[string]any) { firstAddress(p)["first_line"] = "" }, pointer: "/profile/addresses/0/first_line", reason: "blank"},
		{name: "address second line control", mutate: func(p map[string]any) { firstAddress(p)["second_line"] = "Line\n2" }, pointer: "/profile/addresses/0/second_line", reason: "invalid_characters"},
		{name: "address locality blank", mutate: func(p map[string]any) { firstAddress(p)["locality"] = " " }, pointer: "/profile/addresses/0/locality", reason: "blank"},
		{name: "address country unknown", mutate: func(p map[string]any) { firstAddress(p)["country"] = "ZZ" }, pointer: "/profile/addresses/0/country", reason: "unknown_code"},
		{name: "address FAR country has no format", mutate: func(p map[string]any) { firstAddress(p)["country"] = "FAR" }, pointer: "/profile/addresses/0/country", reason: "unknown_code"},
		{name: "address region unknown", mutate: func(p map[string]any) { firstAddress(p)["region"] = "WEST" }, pointer: "/profile/addresses/0/region", reason: "unknown_code"},
		{name: "address region blank", mutate: func(p map[string]any) { firstAddress(p)["region"] = "" }, pointer: "/profile/addresses/0/region", reason: "blank"},
		{name: "address postcode letters", mutate: func(p map[string]any) { firstAddress(p)["postal_code"] = "ABCDE" }, pointer: "/profile/addresses/0/postal_code", reason: "invalid_format"},
		{name: "address postcode wrong length", mutate: func(p map[string]any) { firstAddress(p)["postal_code"] = "1234" }, pointer: "/profile/addresses/0/postal_code", reason: "invalid_format"},
		{name: "email malformed", mutate: func(p map[string]any) { individualContact(p)["email"] = "not-an-email" }, pointer: "/profile/contact/email", reason: "invalid_format"},
		{name: "email blank", mutate: func(p map[string]any) { individualContact(p)["email"] = "" }, pointer: "/profile/contact/email", reason: "blank"},
		{name: "email space", mutate: func(p map[string]any) { individualContact(p)["email"] = "ada@exa mple" }, pointer: "/profile/contact/email", reason: "invalid_format"},
		{name: "email multiple at", mutate: func(p map[string]any) { individualContact(p)["email"] = "a@@b" }, pointer: "/profile/contact/email", reason: "invalid_format"},
		{name: "email empty local", mutate: func(p map[string]any) { individualContact(p)["email"] = "@example.test" }, pointer: "/profile/contact/email", reason: "invalid_format"},
		{name: "phone missing prefix", mutate: func(p map[string]any) { individualContact(p)["phone"] = "12345678" }, pointer: "/profile/contact/phone", reason: "invalid_format"},
		{name: "phone too short", mutate: func(p map[string]any) { individualContact(p)["phone"] = "+1234567" }, pointer: "/profile/contact/phone", reason: "invalid_format"},
		{name: "phone non-digit", mutate: func(p map[string]any) { individualContact(p)["phone"] = "+1234abcd" }, pointer: "/profile/contact/phone", reason: "invalid_format"},
		{name: "phone blank", mutate: func(p map[string]any) { individualContact(p)["phone"] = "" }, pointer: "/profile/contact/phone", reason: "blank"},
		{name: "language unknown", mutate: func(p map[string]any) { individualContact(p)["language"] = "fr" }, pointer: "/profile/contact/language", reason: "unknown_code"},
		{name: "sector unknown", mutate: func(p map[string]any) { p["primary_sector"] = "9999" }, pointer: "/profile/primary_sector", reason: "unknown_code"},
		{name: "sector blank", mutate: func(p map[string]any) { p["primary_sector"] = "" }, pointer: "/profile/primary_sector", reason: "blank"},
		{name: "turnover negative", mutate: func(p map[string]any) { p["annual_turnover"] = "-10.00" }, pointer: "/profile/annual_turnover", reason: "invalid_money"},
		{name: "turnover excess precision", mutate: func(p map[string]any) { p["annual_turnover"] = "10.000" }, pointer: "/profile/annual_turnover", reason: "invalid_money"},
		{name: "turnover too many whole digits", mutate: func(p map[string]any) { p["annual_turnover"] = "123456789012345.00" }, pointer: "/profile/annual_turnover", reason: "invalid_money"},
		{name: "turnover blank", mutate: func(p map[string]any) { p["annual_turnover"] = "" }, pointer: "/profile/annual_turnover", reason: "invalid_money"},
		{name: "employee count negative", mutate: func(p map[string]any) { p["employee_count"] = -1 }, pointer: "/profile/employee_count", reason: "negative"},
		{name: "expected refund negative", mutate: func(p map[string]any) { p["expected_refund"] = "-1.00" }, pointer: "/profile/expected_refund", reason: "invalid_money"},
		{name: "declared assets negative", mutate: func(p map[string]any) { p["declared_net_assets"] = "-1.00" }, pointer: "/profile/declared_net_assets", reason: "invalid_money"},
		{name: "bank reference invalid char", mutate: func(p map[string]any) { p["bank_reference"] = "BAD/TOKEN12" }, pointer: "/profile/bank_reference", reason: "invalid_format"},
		{name: "bank reference wrong length", mutate: func(p map[string]any) { p["bank_reference"] = "SHORT" }, pointer: "/profile/bank_reference", reason: "invalid_format"},
		{name: "bank reference blank", mutate: func(p map[string]any) { p["bank_reference"] = "" }, pointer: "/profile/bank_reference", reason: "blank"},
		{name: "light turnover rejected", purpose: "light", mutate: func(p map[string]any) { p["annual_turnover"] = "100.00" }, pointer: "/profile/annual_turnover", reason: "not_allowed"},
		{name: "light employees rejected", purpose: "light", mutate: func(p map[string]any) { p["employee_count"] = 1 }, pointer: "/profile/employee_count", reason: "not_allowed"},
		{name: "light refund rejected", purpose: "light", mutate: func(p map[string]any) { p["expected_refund"] = "0.00" }, pointer: "/profile/expected_refund", reason: "not_allowed"},
		{name: "light bank rejected", purpose: "light", mutate: func(p map[string]any) { p["bank_reference"] = "BANKREF12345" }, pointer: "/profile/bank_reference", reason: "not_allowed"},
		{name: "individual organisation field", mutate: func(p map[string]any) { p["registered_name"] = "Example" }, pointer: "/profile/registered_name", reason: "not_allowed"},
	}
}

func organisationValidationCases() []validationCase {
	tooLong := strings.Repeat("a", 161)
	return []validationCase{
		{name: "org registered name blank", kind: "organisation", mutate: func(p map[string]any) { p["registered_name"] = " " }, pointer: "/profile/registered_name", reason: "blank"},
		{name: "org registered name control", kind: "organisation", mutate: func(p map[string]any) { p["registered_name"] = "Example\n" }, pointer: "/profile/registered_name", reason: "invalid_characters"},
		{name: "org registered name too long", kind: "organisation", mutate: func(p map[string]any) { p["registered_name"] = tooLong }, pointer: "/profile/registered_name", reason: "too_long"},
		{name: "org trading name control", kind: "organisation", mutate: func(p map[string]any) { p["trading_name"] = "Exco\n" }, pointer: "/profile/trading_name", reason: "invalid_characters"},
		{name: "org legal form unknown", kind: "organisation", mutate: func(p map[string]any) { p["legal_form"] = "unknown_form" }, pointer: "/profile/legal_form", reason: "unknown_code"},
		{name: "org legal form blank", kind: "organisation", mutate: func(p map[string]any) { p["legal_form"] = "" }, pointer: "/profile/legal_form", reason: "blank"},
		{name: "org incorporation country unknown", kind: "organisation", mutate: func(p map[string]any) { p["incorporation_country"] = "ZZ" }, pointer: "/profile/incorporation_country", reason: "unknown_code"},
		{name: "org company number malformed", kind: "organisation", mutate: func(p map[string]any) { p["company_number"] = "1234" }, pointer: "/profile/company_number", reason: "invalid_format"},
		{name: "org company number invalid char", kind: "organisation", mutate: func(p map[string]any) { p["company_number"] = "0000/234" }, pointer: "/profile/company_number", reason: "invalid_format"},
		{name: "org incorporation date invalid", kind: "organisation", mutate: func(p map[string]any) { p["incorporation_date"] = "2020-02-30" }, pointer: "/profile/incorporation_date", reason: "invalid_date"},
		{name: "org incorporation date future", kind: "organisation", mutate: func(p map[string]any) { p["incorporation_date"] = "2030-01-01" }, pointer: "/profile/incorporation_date", reason: "future_date"},
		{name: "org year end invalid calendar date", kind: "organisation", mutate: func(p map[string]any) { p["financial_year_end"] = "2026-02-30" }, pointer: "/profile/financial_year_end", reason: "invalid_date"},
		{name: "org year end wrong shape", kind: "organisation", mutate: func(p map[string]any) { p["financial_year_end"] = "2026-2-3" }, pointer: "/profile/financial_year_end", reason: "invalid_date"},
		{name: "org year end impossible month", kind: "organisation", mutate: func(p map[string]any) { p["financial_year_end"] = "13-01" }, pointer: "/profile/financial_year_end", reason: "invalid_date"},
		{name: "org mixed given names", kind: "organisation", mutate: func(p map[string]any) { p["given_names"] = "Ada" }, pointer: "/profile/given_names", reason: "not_allowed"},
		{name: "org mixed identity", kind: "organisation", mutate: func(p map[string]any) {
			p["identity"] = map[string]any{"document_kind": "card", "issuing_country": "HOME", "document_number": "000000001"}
		}, pointer: "/profile/identity", reason: "not_allowed"},
		{name: "org activity false", kind: "organisation", mutate: func(p map[string]any) { p["economic_activity"] = false }, pointer: "/profile/economic_activity", reason: "must_be_true"},
		{name: "org lei invalid char", kind: "organisation", mutate: func(p map[string]any) { p["lei"] = "BAD/LEI" }, pointer: "/profile/lei", reason: "invalid_format"},
		{name: "org lei wrong length", kind: "organisation", mutate: func(p map[string]any) { p["lei"] = "ABC" }, pointer: "/profile/lei", reason: "invalid_format"},
		{name: "org lei blank", kind: "organisation", mutate: func(p map[string]any) { p["lei"] = "  " }, pointer: "/profile/lei", reason: "blank"},
		{name: "individual lei not allowed", mutate: func(p map[string]any) { p["lei"] = "TEST00SYNTHETICAAA22" }, pointer: "/profile/lei", reason: "not_allowed"},
	}
}

func TestRequestShapeAndRevisionValidation(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	badRequests := []struct {
		name    string
		body    map[string]any
		pointer string
		reason  string
	}{
		{name: "all missing", body: map[string]any{}, pointer: "/kind", reason: "missing"},
		{name: "unknown kind", body: map[string]any{"kind": "animal", "purpose": "full", "profile": map[string]any{}}, pointer: "/kind", reason: "unknown_code"},
		{name: "blank kind", body: map[string]any{"kind": " ", "purpose": "full", "profile": map[string]any{}}, pointer: "/kind", reason: "blank"},
		{name: "unknown purpose", body: map[string]any{"kind": "individual", "purpose": "convert", "profile": map[string]any{}}, pointer: "/purpose", reason: "unknown_code"},
		{name: "profile missing", body: map[string]any{"kind": "individual", "purpose": "full"}, pointer: "/profile", reason: "missing"},
	}
	for _, tc := range badRequests {
		rec := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts", mustJSON(t, tc.body), "")
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("case %q: status = %d, want 422; body=%s", tc.name, rec.Code, rec.Body.String())
			continue
		}
		problem := decodeProblem(t, rec)
		if issue, ok := findIssue(problem.Errors, tc.pointer); !ok || issue.Reason != tc.reason {
			t.Errorf("case %q: issue %+v for %s, want reason %s; all=%+v", tc.name, issue, tc.pointer, tc.reason, problem.Errors)
		}
	}

	forbiddenRec := s.request(t, tokenCheckerA, http.MethodPost, "/api/v1/parties/drafts",
		createBody(t, "individual", "full", map[string]any{}), "")
	assertStatus(t, forbiddenRec, http.StatusForbidden)
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party_application`); got != 0 {
		t.Fatalf("invalid requests created %d applications", got)
	}

	created := createDraft(t, s, tokenOwner, "individual", "full", map[string]any{})
	path := "/api/v1/parties/drafts/" + created.Reference

	missingRevision := s.request(t, tokenOwner, http.MethodPut, path,
		mustJSON(t, map[string]any{"profile": map[string]any{}}), "")
	assertStatus(t, missingRevision, http.StatusUnprocessableEntity)
	if _, ok := findIssue(decodeProblem(t, missingRevision).Errors, "/revision"); !ok {
		t.Fatalf("missing revision errors = %+v", decodeProblem(t, missingRevision).Errors)
	}
	zeroRevision := s.request(t, tokenOwner, http.MethodPut, path,
		mustJSON(t, map[string]any{"revision": 0, "profile": map[string]any{}}), "")
	assertStatus(t, zeroRevision, http.StatusUnprocessableEntity)
	if _, ok := findIssue(decodeProblem(t, zeroRevision).Errors, "/revision"); !ok {
		t.Fatalf("zero revision errors = %+v", decodeProblem(t, zeroRevision).Errors)
	}
	missingProfile := s.request(t, tokenOwner, http.MethodPut, path,
		mustJSON(t, map[string]any{"revision": 1}), "")
	assertStatus(t, missingProfile, http.StatusUnprocessableEntity)
	if _, ok := findIssue(decodeProblem(t, missingProfile).Errors, "/profile"); !ok {
		t.Fatalf("missing profile errors = %+v", decodeProblem(t, missingProfile).Errors)
	}
	if got := scalarInt(t, s.store, `SELECT revision FROM party_application WHERE reference = $1`, created.Reference); got != 1 {
		t.Fatalf("revision after invalid updates = %d, want 1", got)
	}
}

func TestCompletenessNamesMissingFields(t *testing.T) {
	t.Parallel()
	for _, check := range []func(*testing.T, *testServer){assertSparseCompleteness, assertPartialCompleteness, assertNoChannelCompleteness, assertInvalidCompleteness} {
		s := newTestServer(t)
		check(t, s)
		if got := scalarInt(t, s.store, `SELECT count(*) FROM taxpayer`); got != 0 {
			t.Fatalf("identity rows exist with count %d, want 0", got)
		}
	}
}

func assertSparseCompleteness(t *testing.T, s *testServer) {
	t.Helper()
	individual := createDraft(t, s, tokenOwner, "individual", "full", map[string]any{})
	rec := s.request(t, tokenOwner, http.MethodGet,
		"/api/v1/parties/drafts/"+individual.Reference+"/completeness", "", "")
	assertStatus(t, rec, http.StatusOK)
	result := decodeCompleteness(t, rec)
	for _, pointer := range []string{
		"/profile/given_names", "/profile/family_name", "/profile/birth_date",
		"/profile/identity/document_kind", "/profile/identity/issuing_country",
		"/profile/identity/document_number", "/profile/evidence/reference",
		"/profile/addresses", "/profile/contact", "/profile/economic_activity",
		"/profile/import_intent", "/profile/export_intent", "/profile/annual_turnover",
		"/profile/employee_count", "/profile/expected_refund",
	} {
		if issue, ok := findFieldIssue(result.Missing, pointer); !ok || issue.Reason != "missing" {
			t.Errorf("individual completeness missing %s; got %+v", pointer, result.Missing)
		}
	}
	if len(result.Invalid) != 0 || result.Complete || result.IdentityIssued {
		t.Fatalf("individual sparse completeness = %+v", result)
	}

	organisation := createDraft(t, s, tokenOther, "organisation", "full", map[string]any{})
	orgRec := s.request(t, tokenOther, http.MethodGet,
		"/api/v1/parties/drafts/"+organisation.Reference+"/completeness", "", "")
	assertStatus(t, orgRec, http.StatusOK)
	orgResult := decodeCompleteness(t, orgRec)
	for _, pointer := range []string{
		"/profile/registered_name", "/profile/legal_form", "/profile/incorporation_country",
		"/profile/company_number", "/profile/incorporation_date", "/profile/residence_status",
		"/profile/residence_country", "/profile/evidence/reference", "/profile/addresses",
		"/profile/contact", "/profile/economic_activity", "/profile/import_intent",
		"/profile/export_intent", "/profile/annual_turnover", "/profile/employee_count",
		"/profile/expected_refund",
	} {
		if _, ok := findFieldIssue(orgResult.Missing, pointer); !ok {
			t.Errorf("organisation completeness missing %s; got %+v", pointer, orgResult.Missing)
		}
	}
}

func assertPartialCompleteness(t *testing.T, s *testServer) {
	t.Helper()
	partial := validIndividual()
	partial["identity"] = map[string]any{
		"document_kind":   "passport",
		"issuing_country": "HOME",
		"document_number": "AB123456",
	}
	partial["addresses"] = []any{
		map[string]any{
			"use":        "physical",
			"first_line": "1 Main St",
			"locality":   "Town",
			"country":    "HOME",
		},
	}
	partial["contact"] = map[string]any{"email": "ada@example.test"}
	partialDraft := createDraft(t, s, tokenOwner, "individual", "full", partial)
	if partialDraft.Profile.Contact == nil || partialDraft.Profile.Contact.Language == nil || *partialDraft.Profile.Contact.Language != "en" {
		t.Fatalf("default language not applied: %+v", partialDraft.Profile.Contact)
	}
	partialRec := s.request(t, tokenOwner, http.MethodGet,
		"/api/v1/parties/drafts/"+partialDraft.Reference+"/completeness", "", "")
	assertStatus(t, partialRec, http.StatusOK)
	partialResult := decodeCompleteness(t, partialRec)
	for _, pointer := range []string{
		"/profile/identity/document_expiry",
		"/profile/addresses/0/region",
		"/profile/addresses/0/postal_code",
	} {
		if _, ok := findFieldIssue(partialResult.Missing, pointer); !ok {
			t.Errorf("passport/address completeness missing %s; got %+v", pointer, partialResult.Missing)
		}
	}
	if _, ok := findFieldIssue(partialResult.Missing, "/profile/contact"); ok {
		t.Fatalf("contact with email reported missing: %+v", partialResult.Missing)
	}
}

func assertNoChannelCompleteness(t *testing.T, s *testServer) {
	t.Helper()
	noChannel := validIndividual()
	noChannel["contact"] = map[string]any{"language": "en"}
	noChannelDraft := createDraft(t, s, tokenOwner, "individual", "full", noChannel)
	noChannelRec := s.request(t, tokenOwner, http.MethodGet,
		"/api/v1/parties/drafts/"+noChannelDraft.Reference+"/completeness", "", "")
	result := decodeCompleteness(t, noChannelRec)
	if _, ok := findFieldIssue(result.Missing, "/profile/contact"); !ok {
		t.Fatalf("contact without email/phone not reported missing: %+v", result.Missing)
	}
}

func assertInvalidCompleteness(t *testing.T, s *testServer) {
	t.Helper()
	invalidDraft := createDraft(t, s, tokenOwner, "individual", "full", validIndividual())
	if _, err := s.store.Exec(t.Context(),
		`UPDATE party_application_version
		 SET profile = jsonb_set(jsonb_set(jsonb_set(profile, '{birth_date}', '"2030-01-01"'), '{annual_turnover}', '"10.000"'), '{addresses,0,country}', '"ZZ"')
		 WHERE application = $1 AND revision = 1`, invalidDraft.Reference); err != nil {
		t.Fatalf("inject invalid stored fields: %v", err)
	}
	invalidRec := s.request(t, tokenOwner, http.MethodGet,
		"/api/v1/parties/drafts/"+invalidDraft.Reference+"/completeness", "", "")
	assertStatus(t, invalidRec, http.StatusOK)
	invalidResult := decodeCompleteness(t, invalidRec)
	if invalidResult.Complete {
		t.Fatal("invalid stored birth date reported complete")
	}
	if issue, ok := findFieldIssue(invalidResult.Invalid, "/profile/birth_date"); !ok || issue.Reason != "future_date" {
		t.Fatalf("invalid completeness issue = %+v", invalidResult.Invalid)
	}
	if _, ok := findFieldIssue(invalidResult.Invalid, "/profile/annual_turnover"); !ok {
		t.Fatalf("invalid stored turnover not reported: %+v", invalidResult.Invalid)
	}
	if issue, ok := findFieldIssue(invalidResult.Invalid, "/profile/addresses/0/country"); !ok || issue.Reason != "unknown_code" {
		t.Fatalf("invalid stored address country = %+v", issue)
	}
}

func TestLEINormalizationProducesCanonicalStoredValue(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	profile := validOrganisation()
	profile["lei"] = " test00synt-hetic aaa22 "
	created := createDraft(t, s, tokenOwner, "organisation", "full", profile)
	if created.Profile.LEI == nil || *created.Profile.LEI != "TEST00SYNTHETICAAA22" {
		t.Fatalf("normalized lei = %v", created.Profile.LEI)
	}
	if got := scalarString(t, s.store,
		`SELECT profile->>'lei' FROM party_application_version WHERE application = $1 AND revision = 1`,
		created.Reference); got != "TEST00SYNTHETICAAA22" {
		t.Fatalf("stored normalized lei = %q", got)
	}
}

func TestCompanyNumberNormalizationKeepsLeadingZeros(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	profile := validOrganisation()
	profile["company_number"] = "0000-1234"
	created := createDraft(t, s, tokenOwner, "organisation", "full", profile)
	if created.Profile.CompanyNumber == nil || *created.Profile.CompanyNumber != "00001234" {
		t.Fatalf("normalized company number = %v", created.Profile.CompanyNumber)
	}
	if got := scalarString(t, s.store,
		`SELECT profile->>'company_number' FROM party_application_version WHERE application = $1 AND revision = 1`,
		created.Reference); got != "00001234" {
		t.Fatalf("stored normalized company number = %q", got)
	}
}
