package party

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func createSelectionsBody(t *testing.T, purpose string, profile map[string]any, selections any) string {
	t.Helper()
	return mustJSON(t, map[string]any{
		"kind": "individual", "purpose": purpose, "profile": profile, "selections": selections,
	})
}

func TestDraftTaxSelectionsThresholdsAndSafeReasons(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	assertVATThresholdSelections(t, s)
	assertVATDirectSelection(t, newTestServer(t))
	assertPAYESelections(t, newTestServer(t))
	assertCustomsSelections(t, newTestServer(t))
	assertIncomeSelection(t, newTestServer(t))
}

func assertVATThresholdSelections(t *testing.T, s *testServer) {
	t.Helper()
	refused := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts",
		createSelectionsBody(t, "full", withTurnover(validIndividual(), "99999.99"),
			[]any{map[string]any{"type": "vat"}}), "")
	assertStatus(t, refused, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, refused).Errors, "/selections/0"); !ok || issue.Reason != "refused" ||
		!strings.Contains(issue.Detail, countrypack.ReasonTurnoverBelowVoluntary) {
		t.Fatalf("below-threshold VAT errors = %+v", decodeProblem(t, refused).Errors)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party_application`); got != 0 {
		t.Fatalf("refused VAT draft rows = %d, want 0", got)
	}

	voluntaryMissing := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts",
		createSelectionsBody(t, "full", withTurnover(validIndividual(), "100000"),
			[]any{map[string]any{"type": "vat", "voluntary": false}}), "")
	assertStatus(t, voluntaryMissing, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, voluntaryMissing).Errors, "/selections/0/voluntary"); !ok || issue.Reason != "voluntary_election_required" {
		t.Fatalf("voluntary VAT errors = %+v", decodeProblem(t, voluntaryMissing).Errors)
	}

	voluntary := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts",
		createSelectionsBody(t, "full", withTurnover(validIndividual(), "100000"),
			[]any{map[string]any{"type": "vat", "voluntary": true}}), "")
	assertStatus(t, voluntary, http.StatusCreated)
	voluntaryDraft := decodeDraft(t, voluntary)
	if len(voluntaryDraft.Selections) != 1 || voluntaryDraft.Selections[0].Type != "vat" ||
		voluntaryDraft.Selections[0].RequestedStart != "on_completion" || !voluntaryDraft.Selections[0].Voluntary {
		t.Fatalf("stored voluntary selection = %+v", voluntaryDraft.Selections)
	}
	if len(voluntaryDraft.Eligibility) != 1 || voluntaryDraft.Eligibility[0].Outcome != countrypack.TaxOutcomeVoluntaryOnly ||
		voluntaryDraft.Eligibility[0].RuleID != countrypack.TaxRuleVAT ||
		voluntaryDraft.Eligibility[0].PackVersion != "EXAMPLE-1" ||
		!hasReason(voluntaryDraft.Eligibility[0].Reasons, countrypack.ReasonVoluntaryElectionNeeded) {
		t.Fatalf("voluntary VAT eligibility = %+v", voluntaryDraft.Eligibility)
	}
	if got := scalarString(t, s.store,
		`SELECT (selections->0->>'type') || ':' || (selections->0->>'requested_start') || ':' || (selections->0->>'voluntary') FROM party_application WHERE reference = $1`,
		voluntaryDraft.Reference); got != "vat:on_completion:true" {
		t.Fatalf("stored voluntary selection = %q", got)
	}
}

func assertVATDirectSelection(t *testing.T, s *testServer) {
	t.Helper()
	direct := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts",
		createSelectionsBody(t, "full", withTurnover(validIndividual(), "500000"),
			[]any{map[string]any{"type": "vat"}}), "")
	assertStatus(t, direct, http.StatusCreated)
	directDraft := decodeDraft(t, direct)
	if len(directDraft.Eligibility) != 1 || directDraft.Eligibility[0].Outcome != countrypack.TaxOutcomeDirectlyEligible ||
		!hasReason(directDraft.Eligibility[0].Reasons, countrypack.ReasonTurnoverDirect) {
		t.Fatalf("direct VAT eligibility = %+v", directDraft.Eligibility)
	}
	if got := scalarString(t, s.store, `SELECT selections->0->>'type' FROM party_application WHERE reference = $1`, directDraft.Reference); got != "vat" {
		t.Fatalf("stored direct selection type = %q", got)
	}
}

func assertPAYESelections(t *testing.T, s *testServer) {
	t.Helper()
	noEmployees := validIndividual()
	noEmployees["employee_count"] = 0
	payeRefused := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts",
		createSelectionsBody(t, "full", noEmployees, []any{map[string]any{"type": "paye"}}), "")
	assertStatus(t, payeRefused, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, payeRefused).Errors, "/selections/0"); !ok || !strings.Contains(issue.Detail, countrypack.ReasonNoEmployees) {
		t.Fatalf("PAYE no employees errors = %+v", decodeProblem(t, payeRefused).Errors)
	}

	withEmployees := validIndividual()
	withEmployees["employee_count"] = 2
	paye := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts",
		createSelectionsBody(t, "full", withEmployees, []any{map[string]any{"type": "paye"}}), "")
	assertStatus(t, paye, http.StatusCreated)
	if eligibility := decodeDraft(t, paye).Eligibility; len(eligibility) != 1 || eligibility[0].Outcome != countrypack.TaxOutcomeDirectlyEligible ||
		!hasReason(eligibility[0].Reasons, countrypack.ReasonEmployeesPresent) {
		t.Fatalf("PAYE eligibility = %+v", eligibility)
	}
}

func assertCustomsSelections(t *testing.T, s *testServer) {
	t.Helper()
	noTrade := validIndividual()
	noTrade["import_intent"] = false
	noTrade["export_intent"] = false
	customsRefused := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts",
		createSelectionsBody(t, "full", noTrade, []any{map[string]any{"type": "customs_excise"}}), "")
	assertStatus(t, customsRefused, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, customsRefused).Errors, "/selections/0"); !ok || !strings.Contains(issue.Detail, countrypack.ReasonNoTradeIntent) {
		t.Fatalf("customs no intent errors = %+v", decodeProblem(t, customsRefused).Errors)
	}

	customs := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts",
		createSelectionsBody(t, "full", validIndividual(), []any{map[string]any{"type": "customs_excise"}}), "")
	assertStatus(t, customs, http.StatusCreated)
	if eligibility := decodeDraft(t, customs).Eligibility; len(eligibility) != 1 || eligibility[0].Outcome != countrypack.TaxOutcomeDirectlyEligible {
		t.Fatalf("customs eligibility = %+v", eligibility)
	}
}

func assertIncomeSelection(t *testing.T, s *testServer) {
	t.Helper()
	resident := validIndividual()
	resident["economic_activity"] = false
	delete(resident, "primary_sector")
	resident["annual_turnover"] = "0.00"
	resident["employee_count"] = 0
	resident["import_intent"] = false
	resident["export_intent"] = false
	income := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts",
		createSelectionsBody(t, "full", resident, []any{map[string]any{"type": "income_tax"}}), "")
	assertStatus(t, income, http.StatusCreated)
	incomeDraft := decodeDraft(t, income)
	if len(incomeDraft.Eligibility) != 1 || incomeDraft.Eligibility[0].Outcome != countrypack.TaxOutcomeDirectlyEligible ||
		!hasReason(incomeDraft.Eligibility[0].Reasons, countrypack.ReasonResident) {
		t.Fatalf("income tax eligibility = %+v", incomeDraft.Eligibility)
	}
	if got := scalarString(t, s.store, `SELECT selections->0->>'type' FROM party_application WHERE reference = $1`, incomeDraft.Reference); got != "income_tax" {
		t.Fatalf("stored income selection = %q", got)
	}
}

func withTurnover(profile map[string]any, turnover string) map[string]any {
	profile["annual_turnover"] = turnover
	return profile
}

func hasReason(reasons []string, want string) bool {
	for _, reason := range reasons {
		if reason == want {
			return true
		}
	}
	return false
}

func TestDraftSelectionShapeReviseAndProtectedPurposeRules(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	assertSelectionShapeCases(t, s)
	assertSelectionPurposeRules(t, s)
	assertSelectionRevisionRules(t, s)
	assertSelectionGuardedRevision(t, newTestServer(t))
}

func assertSelectionShapeCases(t *testing.T, s *testServer) {
	t.Helper()
	shapeCases := []struct {
		name       string
		selections any
		pointer    string
		reason     string
	}{
		{name: "missing type", selections: []any{map[string]any{"voluntary": false}}, pointer: "/selections/0/type", reason: "missing"},
		{name: "long type", selections: []any{map[string]any{"type": strings.Repeat("a", 41)}}, pointer: "/selections/0/type", reason: "too_long"},
		{name: "unknown type", selections: []any{map[string]any{"type": "stamp_duty"}}, pointer: "/selections/0/type", reason: "unknown_code"},
		{name: "duplicate type", selections: []any{map[string]any{"type": "income_tax"}, map[string]any{"type": "income_tax"}}, pointer: "/selections/1/type", reason: "duplicate"},
		{name: "long start", selections: []any{map[string]any{"type": "income_tax", "requested_start": strings.Repeat("x", 41)}}, pointer: "/selections/0/requested_start", reason: "too_long"},
	}
	for _, tc := range shapeCases {
		assertSelectionShapeCase(t, s, tc.name, tc.selections, tc.pointer, tc.reason)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party_application`); got != 0 {
		t.Fatalf("shape-refused drafts = %d, want 0", got)
	}
}

func assertSelectionShapeCase(t *testing.T, s *testServer, name string, selections any, pointer, reason string) {
	t.Helper()
	rec := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts",
		createSelectionsBody(t, "full", validIndividual(), selections), "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, rec).Errors, pointer); !ok || issue.Reason != reason {
		t.Fatalf("%s errors = %+v, want %s at %s", name, decodeProblem(t, rec).Errors, reason, pointer)
	}
}

func assertSelectionPurposeRules(t *testing.T, s *testServer) {
	t.Helper()
	light := validIndividual()
	delete(light, "annual_turnover")
	delete(light, "employee_count")
	delete(light, "expected_refund")
	lightRec := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts",
		createSelectionsBody(t, "light", light, []any{map[string]any{"type": "income_tax"}}), "")
	assertStatus(t, lightRec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, lightRec).Errors, "/selections"); !ok || issue.Reason != "not_allowed" {
		t.Fatalf("light selection errors = %+v", decodeProblem(t, lightRec).Errors)
	}

	seedApprovedParty(t, s, "party-amt")
	amendment := amendmentPayload(t, nil)
	amendment["selections"] = []any{map[string]any{"type": "income_tax"}}
	amendmentRec := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts", mustJSON(t, amendment), "")
	assertStatus(t, amendmentRec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, amendmentRec).Errors, "/selections"); !ok || issue.Reason != "not_allowed" {
		t.Fatalf("amendment selection errors = %+v", decodeProblem(t, amendmentRec).Errors)
	}
}

func assertSelectionRevisionRules(t *testing.T, s *testServer) {
	t.Helper()
	draft := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts",
		createSelectionsBody(t, "full", withTurnover(validIndividual(), "100000"),
			[]any{map[string]any{"type": "vat", "voluntary": true}}), "")
	assertStatus(t, draft, http.StatusCreated)
	created := decodeDraft(t, draft)
	revisedRec := s.request(t, tokenOwner, http.MethodPut, "/api/v1/parties/drafts/"+created.Reference,
		mustJSON(t, map[string]any{
			"revision": 1, "profile": withTurnover(validIndividual(), "100000"),
			"selections": []any{map[string]any{"type": "income_tax"}},
		}), "")
	assertStatus(t, revisedRec, http.StatusOK)
	revised := decodeDraft(t, revisedRec)
	if revised.Revision != 2 || len(revised.Selections) != 1 || revised.Selections[0].Type != "income_tax" ||
		len(revised.Eligibility) != 1 || revised.Eligibility[0].Outcome != countrypack.TaxOutcomeDirectlyEligible {
		t.Fatalf("revised selection draft = %+v", revised)
	}
	if got := scalarString(t, s.store,
		`SELECT revision || ':' || (selections->0->>'type') FROM party_application WHERE reference = $1`, created.Reference); got != "2:income_tax" {
		t.Fatalf("stored revised selection = %q", got)
	}
	getRec := s.request(t, tokenOwner, http.MethodGet, "/api/v1/parties/drafts/"+created.Reference, "", "")
	assertStatus(t, getRec, http.StatusOK)
	if read := decodeDraft(t, getRec); len(read.Eligibility) != 1 || read.Eligibility[0].Outcome != countrypack.TaxOutcomeDirectlyEligible {
		t.Fatalf("read draft eligibility = %+v", read.Eligibility)
	}
}

func assertSelectionGuardedRevision(t *testing.T, s *testServer) {
	t.Helper()
	guarded := decodeDraft(t, s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts",
		createSelectionsBody(t, "full", withTurnover(validIndividual(), "100000"),
			[]any{map[string]any{"type": "vat", "voluntary": true}}), ""))
	staleProfile := s.request(t, tokenOwner, http.MethodPut, "/api/v1/parties/drafts/"+guarded.Reference,
		mustJSON(t, map[string]any{"revision": 1, "profile": withTurnover(validIndividual(), "80000")}), "")
	assertStatus(t, staleProfile, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, staleProfile).Errors, "/selections/0"); !ok || issue.Reason != "refused" {
		t.Fatalf("revise invalidated selection errors = %+v", decodeProblem(t, staleProfile).Errors)
	}
	if got := scalarString(t, s.store,
		`SELECT revision || ':' || (selections->0->>'type') FROM party_application WHERE reference = $1`, guarded.Reference); got != "1:vat" {
		t.Fatalf("stored draft after refused revise = %q", got)
	}
	cleared := s.request(t, tokenOwner, http.MethodPut, "/api/v1/parties/drafts/"+guarded.Reference,
		mustJSON(t, map[string]any{
			"revision": 1, "profile": withTurnover(validIndividual(), "80000"), "selections": []any{},
		}), "")
	assertStatus(t, cleared, http.StatusOK)
	if got := scalarInt(t, s.store,
		`SELECT jsonb_array_length(selections) FROM party_application WHERE reference = $1`, guarded.Reference); got != 0 {
		t.Fatalf("cleared selection count = %d, want 0", got)
	}
}

func seedApprovedPartyWithSelections(t *testing.T, s *testServer, reference string, selections []countrypack.TaxChoice) {
	t.Helper()
	seedApprovedParty(t, s, reference)
	encoded, err := json.Marshal(selections)
	if err != nil {
		t.Fatalf("marshal seed selections: %v", err)
	}
	if _, err := s.store.Exec(t.Context(),
		`UPDATE party_application SET selections = $2 WHERE reference = $1`, reference+"-app", encoded); err != nil {
		t.Fatalf("seed selections: %v", err)
	}
}

func TestAmendmentDraftRechecksStoredSelections(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	assertAmendmentSeededSelections(t, s)
	assertAmendmentInvalidCases(t, s)
	draft, validProfile := assertAmendmentValidDraft(t, s)
	assertAmendmentRefusedRevise(t, s, draft)
	assertAmendmentSelectionPayloadRules(t, s, draft, validProfile)
}

func assertAmendmentSeededSelections(t *testing.T, s *testServer) {
	t.Helper()
	selections := []countrypack.TaxChoice{
		{Type: countrypack.TaxTypeVAT, RequestedStart: "on_completion", Voluntary: true},
		{Type: countrypack.TaxTypePAYE, RequestedStart: "on_completion"},
		{Type: countrypack.TaxTypeCustomsExcise, RequestedStart: "on_completion"},
	}
	seedApprovedPartyWithSelections(t, s, "party-selected", selections)
	if got := scalarInt(t, s.store, `SELECT jsonb_array_length(selections) FROM party_application WHERE reference = 'party-selected-app'`); got != 3 {
		t.Fatalf("seeded selections = %d, want 3", got)
	}
}

func assertAmendmentInvalidCases(t *testing.T, s *testServer) {
	t.Helper()
	invalidCases := []struct {
		name   string
		mutate func(map[string]any)
		detail string
	}{
		{name: "turnover invalidates VAT", mutate: func(p map[string]any) { p["annual_turnover"] = "50000.00" }, detail: countrypack.ReasonTurnoverBelowVoluntary},
		{name: "employees invalidates PAYE", mutate: func(p map[string]any) { p["employee_count"] = 0 }, detail: countrypack.ReasonNoEmployees},
		{name: "intent invalidates customs", mutate: func(p map[string]any) { p["import_intent"] = false; p["export_intent"] = false }, detail: countrypack.ReasonNoTradeIntent},
	}
	for _, tc := range invalidCases {
		assertAmendmentInvalidCase(t, s, tc.name, tc.mutate, tc.detail)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party_application WHERE purpose = 'profile_amendment'`); got != 0 {
		t.Fatalf("invalid amendments stored = %d, want 0", got)
	}
}

func assertAmendmentInvalidCase(t *testing.T, s *testServer, name string, mutate func(map[string]any), detail string) {
	t.Helper()
	payload := amendmentPayload(t, mutate)
	rec := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts", mustJSON(t, payload), "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, rec).Errors, "/profile"); !ok || issue.Reason != "invalidates_registration" ||
		!strings.Contains(issue.Detail, detail) {
		t.Fatalf("%s errors = %+v", name, decodeProblem(t, rec).Errors)
	}
}

func assertAmendmentValidDraft(t *testing.T, s *testServer) (Draft, map[string]any) {
	t.Helper()
	validProfile := validIndividual()
	validProfile["annual_turnover"] = "200000.00"
	validPayload := map[string]any{"kind": "individual", "purpose": PurposeProfileAmendment, "profile": validProfile}
	validRec := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts", mustJSON(t, validPayload), "")
	assertStatus(t, validRec, http.StatusCreated)
	draft := decodeDraft(t, validRec)
	if len(draft.Selections) != 0 {
		t.Fatalf("amendment draft reapplied selections: %+v", draft.Selections)
	}
	if got := scalarInt(t, s.store, `SELECT jsonb_array_length(selections) FROM party_application WHERE reference = $1`, draft.Reference); got != 0 {
		t.Fatalf("amendment stored selections = %d, want 0", got)
	}
	if got := scalarInt(t, s.store, `SELECT jsonb_array_length(selections) FROM party_application WHERE reference = 'party-selected-app'`); got != 3 {
		t.Fatalf("original selections changed = %d, want 3", got)
	}
	return draft, validProfile
}

func assertAmendmentRefusedRevise(t *testing.T, s *testServer, draft Draft) {
	t.Helper()
	badRevise := validIndividual()
	badRevise["annual_turnover"] = "50000.00"
	reviseRec := s.request(t, tokenOwner, http.MethodPut, "/api/v1/parties/drafts/"+draft.Reference,
		mustJSON(t, map[string]any{"revision": 1, "profile": badRevise}), "")
	assertStatus(t, reviseRec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, reviseRec).Errors, "/profile"); !ok || issue.Reason != "invalidates_registration" {
		t.Fatalf("invalid amendment revise errors = %+v", decodeProblem(t, reviseRec).Errors)
	}
	if got := scalarString(t, s.store,
		`SELECT a.revision::text || ':' || (v.profile->>'annual_turnover') FROM party_application_version v JOIN party_application a ON a.reference = v.application AND a.revision = v.revision WHERE a.reference = $1`, draft.Reference); got != "1:200000.00" {
		t.Fatalf("amendment after refused revise = %q", got)
	}
}

func assertAmendmentSelectionPayloadRules(t *testing.T, s *testServer, draft Draft, validProfile map[string]any) {
	t.Helper()
	amendSelections := amendmentPayload(t, nil)
	amendSelections["subject_party"] = "party-selected"
	amendSelections["selections"] = []any{map[string]any{"type": "income_tax"}}
	rec := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts", mustJSON(t, amendSelections), "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, rec).Errors, "/selections"); !ok || issue.Reason != "not_allowed" {
		t.Fatalf("amendment selection payload errors = %+v", decodeProblem(t, rec).Errors)
	}
	amendRevise := s.request(t, tokenOwner, http.MethodPut, "/api/v1/parties/drafts/"+draft.Reference,
		mustJSON(t, map[string]any{
			"revision": 1, "profile": validProfile,
			"selections": []any{map[string]any{"type": "income_tax"}},
		}), "")
	assertStatus(t, amendRevise, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, amendRevise).Errors, "/selections"); !ok || issue.Reason != "not_allowed" {
		t.Fatalf("amendment selection revise errors = %+v", decodeProblem(t, amendRevise).Errors)
	}
}
