package e2e

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/api"
)

// fieldValidationCase is one bad field value that the real routes must refuse
// with a field problem before accepting a valid value. Immutable fields cannot
// change in a profile amendment, so the amendment accepts their valid existing
// value when the whole profile is resubmitted.
type fieldValidationCase struct {
	name        string
	kind        string
	pointer     string
	reason      string
	immutable   bool
	mutateBad   func(map[string]any)
	mutateValid func(map[string]any)
	value       func(map[string]any) string
}

func fieldContact(profile map[string]any) map[string]any {
	return profile["contact"].(map[string]any)
}

func fieldIdentity(profile map[string]any) map[string]any {
	return profile["identity"].(map[string]any)
}

func fieldAddress(profile map[string]any) map[string]any {
	return profile["addresses"].([]any)[0].(map[string]any)
}

func validFieldProfile(kind string) map[string]any {
	if kind == "organisation" {
		return validOrganisationProfile()
	}
	return validIndividualProfile()
}

func fieldValidationCases() []fieldValidationCase {
	return []fieldValidationCase{
		{
			name: "phone", kind: "individual", pointer: "/profile/contact/phone", reason: "invalid_format",
			mutateBad:   func(p map[string]any) { fieldContact(p)["phone"] = "12345678" },
			mutateValid: func(p map[string]any) { fieldContact(p)["phone"] = "+123456789" },
			value:       func(p map[string]any) string { return fieldContact(p)["phone"].(string) },
		},
		{
			name: "email", kind: "individual", pointer: "/profile/contact/email", reason: "invalid_format",
			mutateBad:   func(p map[string]any) { fieldContact(p)["email"] = "not-an-email" },
			mutateValid: func(p map[string]any) { fieldContact(p)["email"] = "ada.valid@example.test" },
			value:       func(p map[string]any) string { return fieldContact(p)["email"].(string) },
		},
		{
			name: "bank_reference", kind: "individual", pointer: "/profile/bank_reference", reason: "invalid_format",
			mutateBad:   func(p map[string]any) { p["bank_reference"] = "BAD/TOKEN12" },
			mutateValid: func(p map[string]any) { p["bank_reference"] = "BANKVALID123" },
			value:       func(p map[string]any) string { return p["bank_reference"].(string) },
		},
		{
			name: "postcode", kind: "individual", pointer: "/profile/addresses/0/postal_code", reason: "invalid_format",
			mutateBad:   func(p map[string]any) { fieldAddress(p)["postal_code"] = "ABCDE" },
			mutateValid: func(p map[string]any) { fieldAddress(p)["postal_code"] = "54321" },
			value:       func(p map[string]any) string { return fieldAddress(p)["postal_code"].(string) },
		},
		{
			name: "region", kind: "individual", pointer: "/profile/addresses/0/region", reason: "unknown_code",
			mutateBad:   func(p map[string]any) { fieldAddress(p)["region"] = "WEST" },
			mutateValid: func(p map[string]any) { fieldAddress(p)["region"] = "SOUTH" },
			value:       func(p map[string]any) string { return fieldAddress(p)["region"].(string) },
		},
		{
			name: "card_number", kind: "individual", pointer: "/profile/identity/document_number", reason: "invalid_format", immutable: true,
			mutateBad:   func(p map[string]any) { fieldIdentity(p)["document_number"] = "12345" },
			mutateValid: func(p map[string]any) { fieldIdentity(p)["document_number"] = "000000002" },
			value:       func(p map[string]any) string { return fieldIdentity(p)["document_number"].(string) },
		},
		{
			name: "company_number", kind: "organisation", pointer: "/profile/company_number", reason: "invalid_format", immutable: true,
			mutateBad:   func(p map[string]any) { p["company_number"] = "1234" },
			mutateValid: func(p map[string]any) { p["company_number"] = "00005678" },
			value:       func(p map[string]any) string { return p["company_number"].(string) },
		},
		{
			name: "date", kind: "individual", pointer: "/profile/birth_date", reason: "invalid_date", immutable: true,
			mutateBad:   func(p map[string]any) { p["birth_date"] = "1990-02-30" },
			mutateValid: func(p map[string]any) { p["birth_date"] = "1991-02-03" },
			value:       func(p map[string]any) string { return p["birth_date"].(string) },
		},
		{
			name: "amount", kind: "organisation", pointer: "/profile/annual_turnover", reason: "invalid_money",
			mutateBad:   func(p map[string]any) { p["annual_turnover"] = "-10.00" },
			mutateValid: func(p map[string]any) { p["annual_turnover"] = "600000.00" },
			value:       func(p map[string]any) string { return p["annual_turnover"].(string) },
		},
		{
			name: "year_end", kind: "organisation", pointer: "/profile/financial_year_end", reason: "invalid_date",
			mutateBad:   func(p map[string]any) { p["financial_year_end"] = "2026-02-30" },
			mutateValid: func(p map[string]any) { p["financial_year_end"] = "12-31" },
			value:       func(p map[string]any) string { return p["financial_year_end"].(string) },
		},
	}
}

func profileWith(kind string, mutate func(map[string]any)) map[string]any {
	profile := validFieldProfile(kind)
	mutate(profile)
	return profile
}

// TestFieldValidationRefusesBadValuesAndAcceptsValidOnesOnProductionBuild
// walks each field through the real routes with production wiring: a first
// registration draft refuses a malformed value with 422 naming the field and
// leaves no row, then accepts the valid value with the reference, revision and
// profile a screen needs; an existing taxpayer's change request does the same
// and leaves the approved profile untouched until approval.
func TestFieldValidationRefusesBadValuesAndAcceptsValidOnesOnProductionBuild(t *testing.T) {
	t.Parallel()
	for _, tc := range fieldValidationCases() {
		t.Run("first_registration/"+tc.name, func(t *testing.T) {
			t.Parallel()
			a := startApp(t, newTestDatabase(t, "fieldreg"+tc.name).url)
			assertFirstRegistrationFieldJourney(t, a, tc)
		})
		t.Run("change_request/"+tc.name, func(t *testing.T) {
			t.Parallel()
			a := startApp(t, newTestDatabase(t, "fieldchg"+tc.name).url)
			assertChangeRequestFieldJourney(t, a, tc)
		})
	}
}

func assertNoDraftRows(t *testing.T, a *app, step string, wantApplications, wantParties, wantApplicationVersions, wantProfiles int64) {
	t.Helper()
	got := []int64{
		readJSONCount(t, a.store, `SELECT count(*) FROM party_application`),
		readJSONCount(t, a.store, `SELECT count(*) FROM party`),
		readJSONCount(t, a.store, `SELECT count(*) FROM party_application_version`),
		readJSONCount(t, a.store, `SELECT count(*) FROM party_profile_version`),
	}
	want := []int64{wantApplications, wantParties, wantApplicationVersions, wantProfiles}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%s: row counts = %v, want %v", step, got, want)
		}
	}
}

func assertFieldProblem(t *testing.T, step string, resp httpResult, pointer, reason string) {
	t.Helper()
	if err := checkProblem(step, resp, http.StatusUnprocessableEntity); err != nil {
		t.Fatal(err)
	}
	var problem api.Problem
	if err := json.Unmarshal(resp.Body, &problem); err != nil {
		t.Fatalf("%s: decode problem: %v; body=%s", step, err, resp.Body)
	}
	for _, issue := range problem.Errors {
		if issue.Pointer != pointer {
			continue
		}
		if issue.Reason != reason {
			t.Fatalf("%s: %s reason = %q, want %q; errors=%+v", step, pointer, issue.Reason, reason, problem.Errors)
		}
		if strings.TrimSpace(issue.Detail) == "" {
			t.Fatalf("%s: %s detail is empty; errors=%+v", step, pointer, problem.Errors)
		}
		return
	}
	t.Fatalf("%s: pointer %s missing from errors %+v", step, pointer, problem.Errors)
}

func decodeDraftMap(t *testing.T, step string, resp httpResult) map[string]any {
	t.Helper()
	if contentType := resp.Header.Get("Content-Type"); !strings.HasPrefix(contentType, "application/json") {
		t.Fatalf("%s: content-type = %q, want application/json", step, contentType)
	}
	var draft map[string]any
	if err := decodeBody(step, resp, &draft); err != nil {
		t.Fatal(err)
	}
	return draft
}

func assertDraftScreen(t *testing.T, step string, draft map[string]any, kind, purpose string) {
	t.Helper()
	for _, key := range []string{
		"reference", "kind", "purpose", "state", "revision", "source", "maker", "office",
		"pack_version", "profile", "schema", "selections", "capture_due_date", "created_at", "updated_at",
	} {
		if _, ok := draft[key]; !ok {
			t.Fatalf("%s: draft response missing %q: %+v", step, key, draft)
		}
	}
	if ref, _ := draft["reference"].(string); !strings.HasPrefix(ref, "draft-") {
		t.Fatalf("%s: reference = %v, want draft reference", step, draft["reference"])
	}
	if draft["kind"] != kind || draft["purpose"] != purpose || draft["state"] != "draft" || draft["revision"] != float64(1) {
		t.Fatalf("%s: draft = %+v, want %s %s draft revision 1", step, draft, kind, purpose)
	}
	if draft["source"] != "self_service" || draft["owner"] != "principal-applicant-1" || draft["maker"] != "principal-applicant-1" {
		t.Fatalf("%s: draft ownership = %+v", step, draft)
	}
	if office, _ := draft["office"].(string); office == "" {
		t.Fatalf("%s: draft has no serving office: %+v", step, draft)
	}
	if _, ok := draft["profile"].(map[string]any); !ok {
		t.Fatalf("%s: draft profile = %T, want object", step, draft["profile"])
	}
}

func assertFirstRegistrationFieldJourney(t *testing.T, a *app, tc fieldValidationCase) {
	t.Helper()
	badProfile := profileWith(tc.kind, tc.mutateBad)
	badBody, err := draftBody(tc.kind, "full", badProfile)
	if err != nil {
		t.Fatal(err)
	}
	badResp, err := a.do(t.Context(), http.MethodPost, "/api/v1/parties/drafts", testTokenApplicant1, badBody, "")
	if err != nil {
		t.Fatal(err)
	}
	assertFieldProblem(t, "bad first registration "+tc.name, badResp, tc.pointer, tc.reason)
	assertNoDraftRows(t, a, "bad first registration "+tc.name, 0, 0, 0, 0)

	validProfile := profileWith(tc.kind, tc.mutateValid)
	validBody, err := draftBody(tc.kind, "full", validProfile)
	if err != nil {
		t.Fatal(err)
	}
	validResp, err := a.do(t.Context(), http.MethodPost, "/api/v1/parties/drafts", testTokenApplicant1, validBody, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := expectStatus("valid first registration "+tc.name, validResp, http.StatusCreated); err != nil {
		t.Fatal(err)
	}
	draft := decodeDraftMap(t, "valid first registration "+tc.name, validResp)
	assertDraftScreen(t, "valid first registration "+tc.name, draft, tc.kind, "full")
	profile := draft["profile"].(map[string]any)
	if got, want := tc.value(profile), tc.value(validProfile); got != want {
		t.Fatalf("valid first registration %s: saved %s = %q, want %q; profile=%+v", tc.name, tc.pointer, got, want, profile)
	}
	reference := draft["reference"].(string)
	if got := readJSONCount(t, a.store, `SELECT count(*) FROM party_application WHERE reference = $1 AND kind = $2 AND purpose = 'full'`, reference, tc.kind); got != 1 {
		t.Fatalf("valid first registration %s: stored applications = %d, want 1", tc.name, got)
	}
	assertNoDraftRows(t, a, "valid first registration "+tc.name, 1, 0, 1, 0)
}

func approveFieldProfile(t *testing.T, a *app, kind string, profile map[string]any) applicationResponse {
	t.Helper()
	body, err := draftBody(kind, "full", profile)
	if err != nil {
		t.Fatal(err)
	}
	created, err := a.do(t.Context(), http.MethodPost, "/api/v1/parties/drafts", testTokenApplicant1, body, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := expectStatus("setup create party draft", created, http.StatusCreated); err != nil {
		t.Fatal(err)
	}
	var draft draftResponse
	if err := decodeBody("setup create party draft", created, &draft); err != nil {
		t.Fatal(err)
	}
	submitBody, err := encodeBody(map[string]any{"revision": 1})
	if err != nil {
		t.Fatal(err)
	}
	submitted, err := a.do(t.Context(), http.MethodPost, "/api/v1/registrations/"+draft.Reference+"/submit",
		testTokenApplicant1, submitBody, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := expectStatus("setup submit party application", submitted, http.StatusOK); err != nil {
		t.Fatal(err)
	}
	approved, err := a.do(t.Context(), http.MethodPost, "/api/v1/registrations/"+draft.Reference+"/approve",
		testTokenCheckerA, mustApprove(1), "")
	if err != nil {
		t.Fatal(err)
	}
	if err := expectStatus("setup approve party application", approved, http.StatusOK); err != nil {
		t.Fatal(err)
	}
	var completed applicationResponse
	if err := decodeBody("setup approve party application", approved, &completed); err != nil {
		t.Fatal(err)
	}
	if completed.State != "completed" || completed.Party == "" || completed.Taxpayer == nil ||
		completed.Taxpayer.TIN == "" || completed.Taxpayer.Status != "active" {
		t.Fatalf("setup approved party = %+v", completed)
	}
	return completed
}

func storedProfileText(t *testing.T, a *app, party string) string {
	t.Helper()
	var profile string
	if err := a.store.QueryRow(t.Context(),
		`SELECT profile::text FROM party_profile_version WHERE party = $1 AND revision = 1`, party,
	).Scan(&profile); err != nil {
		t.Fatalf("read stored approved profile: %v", err)
	}
	return profile
}

func assertChangeRequestFieldJourney(t *testing.T, a *app, tc fieldValidationCase) {
	t.Helper()
	baseProfile := validFieldProfile(tc.kind)
	approved := approveFieldProfile(t, a, tc.kind, baseProfile)
	applicationsBefore := readJSONCount(t, a.store, `SELECT count(*) FROM party_application`)
	profileBefore := storedProfileText(t, a, approved.Party)

	amendmentRequest := func(profile map[string]any) string {
		t.Helper()
		body, err := encodeBody(map[string]any{
			"kind": tc.kind, "purpose": "profile_amendment", "subject_party": approved.Party,
			"prior_party_revision": 1, "profile": profile,
		})
		if err != nil {
			t.Fatal(err)
		}
		return body
	}

	badBody := amendmentRequest(profileWith(tc.kind, tc.mutateBad))
	badResp, err := a.do(t.Context(), http.MethodPost, "/api/v1/parties/drafts", testTokenApplicant1, badBody, "")
	if err != nil {
		t.Fatal(err)
	}
	assertFieldProblem(t, "bad change request "+tc.name, badResp, tc.pointer, tc.reason)
	if got := readJSONCount(t, a.store, `SELECT count(*) FROM party_application`); got != applicationsBefore {
		t.Fatalf("bad change request %s: applications = %d, want %d", tc.name, got, applicationsBefore)
	}
	if got := storedProfileText(t, a, approved.Party); got != profileBefore {
		t.Fatalf("bad change request %s changed approved profile: got %s want %s", tc.name, got, profileBefore)
	}

	validProfile := validFieldProfile(tc.kind)
	if !tc.immutable {
		tc.mutateValid(validProfile)
	}
	validResp, err := a.do(t.Context(), http.MethodPost, "/api/v1/parties/drafts", testTokenApplicant1, amendmentRequest(validProfile), "")
	if err != nil {
		t.Fatal(err)
	}
	if err := expectStatus("valid change request "+tc.name, validResp, http.StatusCreated); err != nil {
		t.Fatal(err)
	}
	draft := decodeDraftMap(t, "valid change request "+tc.name, validResp)
	assertDraftScreen(t, "valid change request "+tc.name, draft, tc.kind, "profile_amendment")
	if draft["subject_party"] != approved.Party || draft["prior_party_revision"] != float64(1) {
		t.Fatalf("valid change request %s: target = %+v, want subject %s prior revision 1", tc.name, draft, approved.Party)
	}
	profile := draft["profile"].(map[string]any)
	if got, want := tc.value(profile), tc.value(validProfile); got != want {
		t.Fatalf("valid change request %s: saved %s = %q, want %q; profile=%+v", tc.name, tc.pointer, got, want, profile)
	}
	reference := draft["reference"].(string)
	if got := readJSONCount(t, a.store, `SELECT count(*) FROM party_application WHERE reference = $1 AND purpose = 'profile_amendment' AND party_ref = $2 AND prior_party_revision = 1`, reference, approved.Party); got != 1 {
		t.Fatalf("valid change request %s: stored amendment rows = %d, want 1", tc.name, got)
	}
	if got := readJSONCount(t, a.store, `SELECT count(*) FROM party_application`); got != applicationsBefore+1 {
		t.Fatalf("valid change request %s: applications = %d, want %d", tc.name, got, applicationsBefore+1)
	}
	if got := storedProfileText(t, a, approved.Party); got != profileBefore {
		t.Fatalf("valid change request %s changed approved profile before approval: got %s want %s", tc.name, got, profileBefore)
	}
	if got := readJSONCount(t, a.store, `SELECT count(*) FROM party_profile_version WHERE party = $1`, approved.Party); got != 1 {
		t.Fatalf("valid change request %s: approved profile versions = %d, want 1", tc.name, got)
	}
}

func TestMicroTraderRefusesBadPhoneAndPostcodeOnMobilePageAndTextMenu(t *testing.T) {
	t.Parallel()
	for _, channel := range []struct {
		name string
		path string
	}{
		{name: "mobile_page", path: mobilePath},
		{name: "text_menu", path: ussdPath},
	} {
		t.Run(channel.name, func(t *testing.T) {
			t.Parallel()
			a := startApp(t, newTestDatabase(t, "microfield"+channel.name).url)
			assertMicroFieldRefusals(t, a, channel.path)
		})
	}
}

type microFieldStep struct {
	label     string
	answer    string
	bad       string
	wantError string
	badColumn string
	nextLabel string
}

func microFieldSteps() []microFieldStep {
	return []microFieldStep{
		{label: "Given names", answer: "Ada", nextLabel: "Family name"},
		{label: "Family name", answer: "Lovelace", nextLabel: "Birth date"},
		{label: "Birth date", answer: "1990-01-01", nextLabel: "Identity card number"},
		{label: "Identity card number", answer: "000000001", nextLabel: "Evidence reference"},
		{label: "Evidence reference", answer: "PROOF12345", nextLabel: "Street address"},
		{label: "Street address", answer: "1 Main St", nextLabel: "Town or locality"},
		{label: "Town or locality", answer: "Town", nextLabel: "Region"},
		{label: "Region", answer: "NORTH", nextLabel: "Postal code"},
		{
			label: "Postal code", answer: "12345", bad: "ABCDE",
			wantError: "does not match the postal code format",
			badColumn: `SELECT COALESCE(profile->'addresses'->0->>'postal_code', '') FROM party_application_version WHERE application = $1 AND revision = $2`,
			nextLabel: "Phone with country code",
		},
		{
			label: "Phone with country code", answer: "+12345678", bad: "12345678",
			wantError: "must match the phone format",
			badColumn: `SELECT COALESCE(profile->'contact'->>'phone', '') FROM party_application_version WHERE application = $1 AND revision = $2`,
			nextLabel: "Business sector",
		},
		{label: "Business sector", answer: "6201", nextLabel: "Annual turnover"},
		{label: "Annual turnover", answer: "50000.00", nextLabel: "Number of employees"},
		{label: "Number of employees", answer: "0"},
	}
}

func microFieldForm(reference, revision string) url.Values {
	return url.Values{"token": {testTokenApplicant1}, "reference": {reference}, "revision": {revision}}
}

func assertMicroBadFieldAnswer(t *testing.T, a *app, path, reference, revision string, step microFieldStep) {
	t.Helper()
	form := microFieldForm(reference, revision)
	form.Set("answer", step.bad)
	refused := microScreen(t, a, path, form)
	refusedRef, refusedRev := microSession(t, path, refused)
	if refusedRef != reference || refusedRev != revision {
		t.Fatalf("%s bad %s changed session from %s/%s to %s/%s: %s",
			path, step.label, reference, revision, refusedRef, refusedRev, refused)
	}
	if !strings.Contains(refused, step.wantError) || !strings.Contains(refused, step.label) {
		t.Fatalf("%s bad %s did not show field error %q: %s", path, step.label, step.wantError, refused)
	}
	var stored string
	if err := a.store.QueryRow(t.Context(), step.badColumn, reference, mustRevisionInt(t, revision)).Scan(&stored); err != nil {
		t.Fatalf("%s bad %s read stored value: %v", path, step.label, err)
	}
	if stored != "" {
		t.Fatalf("%s bad %s stored %q despite refusal", path, step.label, stored)
	}
	if got := readJSONCount(t, a.store, `SELECT count(*) FROM party_application_version WHERE application = $1`, reference); got != mustRevisionInt(t, revision) {
		t.Fatalf("%s bad %s stored versions = %d, want %s", path, step.label, got, revision)
	}
}

func assertMicroSubmitPrompt(t *testing.T, path, page string) {
	t.Helper()
	if path == mobilePath && !strings.Contains(page, `name="action" value="submit"`) {
		t.Fatalf("mobile page did not offer submit: %s", page)
	}
	if path == ussdPath && !strings.Contains(page, "Enter 1 to submit") {
		t.Fatalf("text menu did not offer submit: %s", page)
	}
}

func assertMicroSubmitted(t *testing.T, a *app, path, reference, revision string) {
	t.Helper()
	submit := microFieldForm(reference, revision)
	submit.Set("answer", "1")
	submit.Set("action", "submit")
	result := microScreen(t, a, path, submit)
	if !strings.Contains(result, "Submitted") || strings.Count(result, reference) != 1 {
		t.Fatalf("%s submit result = %s, want one reference %s", path, result, reference)
	}
	if got := readJSONCount(t, a.store, `SELECT count(*) FROM party_application WHERE reference = $1 AND submitted_at IS NOT NULL`, reference); got != 1 {
		t.Fatalf("%s submitted rows = %d, want 1", path, got)
	}
}

func assertMicroFieldRefusals(t *testing.T, a *app, path string) {
	t.Helper()
	open := url.Values{"token": {testTokenApplicant1}, "key": {"bad-field-value"}}
	page := microScreen(t, a, path, open)
	reference, revision := microSession(t, path, page)
	if !strings.Contains(page, "Given names") {
		t.Fatalf("%s did not open on Given names: %s", path, page)
	}
	for _, step := range microFieldSteps() {
		if !strings.Contains(page, step.label) {
			t.Fatalf("%s expected question %q, page=%s", path, step.label, page)
		}
		if step.bad != "" {
			assertMicroBadFieldAnswer(t, a, path, reference, revision, step)
		}
		form := microFieldForm(reference, revision)
		form.Set("answer", step.answer)
		page = microScreen(t, a, path, form)
		nextRef, nextRev := microSession(t, path, page)
		if nextRef != reference {
			t.Fatalf("%s accepted %s changed reference to %s", path, step.label, nextRef)
		}
		if step.nextLabel != "" && !strings.Contains(page, step.nextLabel) {
			t.Fatalf("%s accepted %s did not show next prompt %q: %s", path, step.label, step.nextLabel, page)
		}
		revision = nextRev
	}
	assertMicroSubmitPrompt(t, path, page)
	assertMicroSubmitted(t, a, path, reference, revision)
}

func mustRevisionInt(t *testing.T, revision string) int64 {
	t.Helper()
	value, err := strconv.ParseInt(revision, 10, 64)
	if err != nil {
		t.Fatalf("revision %q is not an integer", revision)
	}
	return value
}
