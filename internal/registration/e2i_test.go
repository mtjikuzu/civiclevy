package registration

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

const e2iPostalPreferencePath = "/profile/contact/postal_preference"

func e2iApproveIndividual(t *testing.T, s *testServer, number, given, family string) Application {
	t.Helper()
	draft := createDraft(t, s, tokenOwner, "individual", "full",
		withAddress(individualWith(number, given, family), "1 Main St"))
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, rec, http.StatusOK)
	return decodeApp(t, rec)
}

func e2iSubmitComplete(t *testing.T, s *testServer, reference string) *httptest.ResponseRecorder {
	t.Helper()
	return s.request(t, tokenOwner, http.MethodPost, submitPath(reference), mustJSON(t, map[string]any{
		"revision": 1, "step_up_proof": "step-up-proof-123",
		"evidence_references": []string{"EVIDENCE12345"},
	}), "")
}

func e2iPersonProfile(number, given, family, postalPreference string) map[string]any {
	profile := withAddress(individualWith(number, given, family), "1 Main St")
	if postalPreference != "" {
		contact := profile["contact"].(map[string]any)
		contact["postal_preference"] = postalPreference
	}
	return profile
}

func e2iEffectiveName(t *testing.T, s *testServer, partyRef string, revision int) (string, string) {
	t.Helper()
	given := scalarString(t, s.store,
		`SELECT profile->>'given_names' FROM party_profile_version WHERE party = $1 AND revision = $2`,
		partyRef, revision)
	family := scalarString(t, s.store,
		`SELECT profile->>'family_name' FROM party_profile_version WHERE party = $1 AND revision = $2`,
		partyRef, revision)
	return given, family
}

func e2iEffectiveYearEnd(t *testing.T, s *testServer, partyRef string, revision int) string {
	t.Helper()
	return scalarString(t, s.store,
		`SELECT profile->>'financial_year_end' FROM party_profile_version WHERE party = $1 AND revision = $2`,
		partyRef, revision)
}

func TestE2iCase1PostalPreference(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	proposed := e2iPersonProfile("000000001", "Ada", "Lovelace", "postal")
	amendment := createAmendment(t, s, proposed)

	rec := s.request(t, tokenOwner, http.MethodPost, submitPath(amendment.Reference),
		mustJSON(t, map[string]any{"revision": 1, "one_time_code": DefaultOneTimeCode}), "")
	assertStatus(t, rec, http.StatusOK)
	completed := decodeApp(t, rec)
	if completed.State != StateCompleted {
		t.Fatalf("postal preference state = %q, want completed", completed.State)
	}
	if completed.TierRouting == nil || completed.TierRouting.Tier != countrypack.ChangeTierLow ||
		!completed.TierRouting.OneTimeVerified {
		t.Fatalf("postal preference route = %+v", completed.TierRouting)
	}
	if len(completed.TierRouting.DriverFields) != 1 ||
		completed.TierRouting.DriverFields[0] != e2iPostalPreferencePath {
		t.Fatalf("postal preference drivers = %v", completed.TierRouting.DriverFields)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM party_application WHERE reference = $1 AND state IN ('submitted', 'held')`,
		amendment.Reference); got != 0 {
		t.Fatalf("postal preference review rows = %d, want 0", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM contact_alert WHERE application = $1 AND state = 'dispatched'`,
		amendment.Reference); got != 1 {
		t.Fatalf("postal preference confirmations = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM contact_alert
		 WHERE application = $1 AND field_path = $2 AND channel = 'email'
		   AND recipient = 'ada@example.test' AND side = 'new'`,
		amendment.Reference, e2iPostalPreferencePath); got != 1 {
		t.Fatalf("postal preference owner confirmation rows = %d, want 1", got)
	}
	if got := scalarString(t, s.store,
		`SELECT profile->'contact'->>'postal_preference'
		 FROM party_profile_version WHERE party = $1 AND revision = 2`, approved.Party); got != "postal" {
		t.Fatalf("effective postal preference = %q, want postal", got)
	}
}

func TestE2iPostalAddressConfirm(t *testing.T) {
	t.Parallel()
	for _, channel := range []string{"email", "phone"} {
		t.Run(channel, func(t *testing.T) {
			t.Parallel()
			e2iAssertPostalAddressConfirm(t, channel)
		})
	}
}

func e2iAssertPostalAddressConfirm(t *testing.T, channel string) {
	t.Helper()
	s := newTestServer(t)
	base := withAddress(individualWith("000000001", "Ada", "Lovelace"), "1 Main St")
	if channel == "phone" {
		base["contact"] = map[string]any{"phone": "+12345678"}
	}
	draft := createDraft(t, s, tokenOwner, "individual", "full", base)
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
	approveRec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, approveRec, http.StatusOK)
	approved := decodeApp(t, approveRec)
	proposed := withAddress(individualWith("000000001", "Ada", "Lovelace"), "1 Main St")
	if channel == "phone" {
		proposed["contact"] = map[string]any{"phone": "+12345678"}
	}
	proposed["addresses"] = append(proposed["addresses"].([]any), map[string]any{
		"use": "postal", "first_line": "PO Box 9", "locality": "Town",
		"region": "NORTH", "postal_code": "12345", "country": "HOME",
	})
	amendment := createAmendment(t, s, proposed)
	rec := s.request(t, tokenOwner, http.MethodPost, submitPath(amendment.Reference),
		mustJSON(t, map[string]any{"revision": 1, "one_time_code": DefaultOneTimeCode}), "")
	assertStatus(t, rec, http.StatusOK)
	completed := decodeApp(t, rec)
	if completed.State != StateCompleted || completed.TierRouting == nil ||
		completed.TierRouting.Tier != countrypack.ChangeTierLow {
		t.Fatalf("postal address state/route = %q/%+v", completed.State, completed.TierRouting)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM contact_alert WHERE application = $1 AND state = 'dispatched'`,
		amendment.Reference); got != 1 {
		t.Fatalf("postal address confirmations = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM party_profile_version WHERE party = $1`, approved.Party); got != 2 {
		t.Fatalf("postal address profile versions = %d, want 2", got)
	}
}

func TestE2iCase2NameAndYearEnd(t *testing.T) {
	t.Parallel()
	t.Run("name", runE2iCase2Name)
	t.Run("year end", runE2iCase2YearEnd)
}

func runE2iCase2Name(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := e2iApproveIndividual(t, s, "000000011", "Grace", "Hopper")
	proposed := e2iPersonProfile("000000011", "Katherine", "Johnson", "")
	incomplete := createAmendment(t, s, proposed)
	assertStatus(t, submitDraft(t, s, tokenOwner, incomplete.Reference, 1, ""), http.StatusOK)

	if given, family := e2iEffectiveName(t, s, approved.Party, 1); given != "Grace" || family != "Hopper" {
		t.Fatalf("effective name after incomplete submission = %q %q", given, family)
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(incomplete.Reference),
		reviewApproveBody(t, 1), ""), http.StatusConflict)
	if given, family := e2iEffectiveName(t, s, approved.Party, 1); given != "Grace" || family != "Hopper" {
		t.Fatalf("effective name after refused approval = %q %q", given, family)
	}
	e2iRejectAndAssert(t, s, incomplete.Reference)

	complete := createAmendment(t, s, proposed)
	rec := e2iSubmitComplete(t, s, complete.Reference)
	assertStatus(t, rec, http.StatusOK)
	if got := decodeApp(t, rec).State; got != StateSubmitted {
		t.Fatalf("complete legal name state = %q, want submitted", got)
	}
	if given, family := e2iEffectiveName(t, s, approved.Party, 1); given != "Grace" || family != "Hopper" {
		t.Fatalf("legal name auto-applied without checker: %q %q", given, family)
	}
	e2iApproveComplete(t, s, approved.Party, complete.Reference)
	if given, family := e2iEffectiveName(t, s, approved.Party, 2); given != "Katherine" || family != "Johnson" {
		t.Fatalf("effective legal name after checker = %q %q", given, family)
	}
}

func runE2iCase2YearEnd(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	base := e2gCompanyProfile("6201", "02-28", "1 Main St")
	approved := e2gApproveCompany(t, s, base)
	proposed := e2gCompanyProfile("6201", "12-31", "1 Main St")
	incomplete := createDraft(t, s, tokenOwner, "organisation", PurposeProfileAmendment, proposed)
	assertStatus(t, submitDraft(t, s, tokenOwner, incomplete.Reference, 1, ""), http.StatusOK)

	if got := e2iEffectiveYearEnd(t, s, approved.Party, 1); got != "02-28" {
		t.Fatalf("effective year end after incomplete submission = %q", got)
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(incomplete.Reference),
		reviewApproveBody(t, 1), ""), http.StatusConflict)
	if got := e2iEffectiveYearEnd(t, s, approved.Party, 1); got != "02-28" {
		t.Fatalf("effective year end after refused approval = %q", got)
	}
	e2iRejectAndAssert(t, s, incomplete.Reference)

	complete := createDraft(t, s, tokenOwner, "organisation", PurposeProfileAmendment, proposed)
	rec := e2iSubmitComplete(t, s, complete.Reference)
	assertStatus(t, rec, http.StatusOK)
	if got := decodeApp(t, rec).State; got != StateSubmitted {
		t.Fatalf("complete year end state = %q, want submitted", got)
	}
	if got := e2iEffectiveYearEnd(t, s, approved.Party, 1); got != "02-28" {
		t.Fatalf("year end auto-applied without checker: %q", got)
	}
	e2iApproveComplete(t, s, approved.Party, complete.Reference)
	if got := e2iEffectiveYearEnd(t, s, approved.Party, 2); got != "12-31" {
		t.Fatalf("effective year end after checker = %q", got)
	}
}

func e2iRejectAndAssert(t *testing.T, s *testServer, reference string) {
	t.Helper()
	rec := s.request(t, tokenCheckerA, http.MethodPost, rejectPath(reference), actionBody(t, 1, "incomplete tier 3 request"), "")
	assertStatus(t, rec, http.StatusOK)
	if got := decodeApp(t, rec).State; got != StateRejected {
		t.Fatalf("rejected incomplete state = %q", got)
	}
}

func e2iApproveComplete(t *testing.T, s *testServer, partyRef, reference string) {
	t.Helper()
	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(reference), reviewApproveBody(t, 1), "")
	assertStatus(t, rec, http.StatusOK)
	if got := decodeApp(t, rec).State; got != StateCompleted {
		t.Fatalf("approved state = %q, want completed", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party_profile_version WHERE party = $1`, partyRef); got != 2 {
		t.Fatalf("profile versions after approval = %d, want 2", got)
	}
}

func TestE2iTier3MissingProof(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, kind, missing string }{
		{"name_step", "name", "step_up"},
		{"name_evidence", "name", "evidence"},
		{"year_end_step", "year_end", "step_up"},
		{"year_end_evidence", "year_end", "evidence"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runE2iTier3MissingProof(t, tc.kind, tc.missing)
		})
	}
}

func runE2iTier3MissingProof(t *testing.T, kind, missing string) {
	t.Helper()
	s := newTestServer(t)
	body := map[string]any{"revision": 1}
	partyRef, reference := e2iTier3MissingProofSetup(t, s, kind)
	if missing == "step_up" {
		body["evidence_references"] = []string{"EVIDENCE12345"}
	} else {
		body["step_up_proof"] = "step-up-proof-123"
	}
	rec := s.request(t, tokenOwner, http.MethodPost, submitPath(reference), mustJSON(t, body), "")
	assertStatus(t, rec, http.StatusOK)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(reference),
		reviewApproveBody(t, 1), ""), http.StatusConflict)
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party_profile_version WHERE party = $1`, partyRef); got != 1 {
		t.Fatalf("profile versions after incomplete tier 3 = %d, want 1", got)
	}
	if kind == "name" {
		if given, family := e2iEffectiveName(t, s, partyRef, 1); given != "Grace" || family != "Hopper" {
			t.Fatalf("legal name changed without %s: %q %q", missing, given, family)
		}
		return
	}
	if got := e2iEffectiveYearEnd(t, s, partyRef, 1); got != "02-28" {
		t.Fatalf("year end changed without %s: %q", missing, got)
	}
}

func e2iTier3MissingProofSetup(t *testing.T, s *testServer, kind string) (partyRef, reference string) {
	t.Helper()
	if kind == "name" {
		approved := e2iApproveIndividual(t, s, "000000011", "Grace", "Hopper")
		amendment := createAmendment(t, s, e2iPersonProfile("000000011", "Katherine", "Johnson", ""))
		return approved.Party, amendment.Reference
	}
	approved := e2gApproveCompany(t, s, e2gCompanyProfile("6201", "02-28", "1 Main St"))
	amendment := createDraft(t, s, tokenOwner, "organisation", PurposeProfileAmendment,
		e2gCompanyProfile("6201", "12-31", "1 Main St"))
	return approved.Party, amendment.Reference
}

func TestE2iCompleteTier3Waits(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := e2iApproveIndividual(t, s, "000000011", "Grace", "Hopper")
	amendment := createAmendment(t, s, e2iPersonProfile("000000011", "Katherine", "Johnson", ""))
	rec := e2iSubmitComplete(t, s, amendment.Reference)
	assertStatus(t, rec, http.StatusOK)
	submitted := decodeApp(t, rec)
	if submitted.State != StateSubmitted || submitted.CompletedAt != nil {
		t.Fatalf("complete tier 3 auto-applied: %+v", submitted)
	}
	if got := scalarString(t, s.store,
		`SELECT outcome FROM verification_check
		 WHERE application = $1 AND revision = 1 AND provider = 'civil'
		 ORDER BY cycle DESC, attempt DESC, id DESC LIMIT 1`, amendment.Reference); got != CheckOutcomePassed {
		t.Fatalf("civil definitive match outcome = %q, want passed", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'application_approved'`,
		approved.Party); got != 0 {
		t.Fatalf("spurious approval history after complete tier 3 submit = %d", got)
	}
	if given, family := e2iEffectiveName(t, s, approved.Party, 1); given != "Grace" || family != "Hopper" {
		t.Fatalf("tier 3 changed effective profile before checker: %q %q", given, family)
	}
	e2iApproveComplete(t, s, approved.Party, amendment.Reference)
	if given, family := e2iEffectiveName(t, s, approved.Party, 2); given != "Katherine" || family != "Johnson" {
		t.Fatalf("effective name after independent checker = %q %q", given, family)
	}
}

func TestE2iContributorBlocked(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	e2mForceReview(s)
	approved := approveIndividual(t, s)
	proposed := withAddress(individualWith("000000001", "Ada", "Lovelace"), "2 Contributor Road")
	body := mustJSON(t, map[string]any{
		"kind": "individual", "purpose": PurposeProfileAmendment,
		"subject_party": approved.Party, "profile": proposed,
	})
	rec := s.request(t, tokenMakerCheckerA, http.MethodPost, "/api/v1/parties/drafts", body, "")
	assertStatus(t, rec, http.StatusCreated)
	var draft struct {
		Reference string `json:"reference"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &draft); err != nil {
		t.Fatalf("decode contributor draft: %v", err)
	}
	uploadContributorProofs(t, s, draft.Reference)
	submit := s.request(t, tokenMakerCheckerA, http.MethodPost, submitPath(draft.Reference),
		walkInSubmitBody(t, walkInPayload([]string{"IDPROOF01", "IDPROOF02"}, []string{"POA0000001"}, false, ""), nil), "")
	assertStatus(t, submit, http.StatusOK)
	if got := decodeApp(t, submit).State; got != StateSubmitted {
		t.Fatalf("contributor amendment state = %q, want submitted", got)
	}
	assertStatus(t, s.request(t, tokenMakerCheckerA, http.MethodPost, approvePath(draft.Reference),
		reviewApproveBody(t, 1), ""), http.StatusForbidden)
	if got := effectiveFirstLine(t, s, approved.Party); got != "1 Main St" {
		t.Fatalf("contributor approval changed address: %q", got)
	}
	rec = s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, rec, http.StatusOK)
	if got := scalarString(t, s.store,
		`SELECT profile->'addresses'->0->>'first_line'
		 FROM party_profile_version WHERE party = $1 AND revision = 2`, approved.Party); got != "2 Contributor Road" {
		t.Fatalf("independent checker address = %q", got)
	}
}

func TestE2iPackTiers(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	lowPaths := []string{
		"/profile/contact/phone",
		"/profile/contact/email",
		"/profile/contact/language",
		"/profile/contact/correspondence",
		"/profile/contact/postal",
		"/profile/contact/correspondence_preference",
		"/profile/contact/postal_preference",
		"/profile/correspondence_preference",
		"/profile/postal_preference",
	}
	for _, path := range lowPaths {
		if got := s.pack.ChangeTierForField(path); got != countrypack.ChangeTierLow {
			t.Fatalf("%s tier = %d, want low", path, got)
		}
	}
	highPaths := []string{
		"/profile/given_names",
		"/profile/family_name",
		"/profile/registered_name",
		"/profile/financial_year_end",
		"/profile/bank_reference",
	}
	for _, path := range highPaths {
		if got := s.pack.ChangeTierForField(path); got != countrypack.ChangeTierHigh {
			t.Fatalf("%s tier = %d, want high", path, got)
		}
	}
}
