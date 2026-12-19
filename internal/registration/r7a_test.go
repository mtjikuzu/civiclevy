package registration

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

func selectionDraftBody(t *testing.T, kind, purpose string, profile map[string]any, selections any) string {
	t.Helper()
	return mustJSON(t, map[string]any{
		"kind": kind, "purpose": purpose, "profile": profile, "selections": selections,
	})
}

func createDraftWithSelections(t *testing.T, s *testServer, profile map[string]any, selections any) party.Draft {
	t.Helper()
	rec := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts",
		selectionDraftBody(t, "individual", "full", profile, selections), "")
	assertStatus(t, rec, http.StatusCreated)
	var draft party.Draft
	if err := json.Unmarshal(rec.Body.Bytes(), &draft); err != nil {
		t.Fatalf("decode selection draft: %v", err)
	}
	return draft
}

func evalHasReason(reasons []string, want string) bool {
	for _, reason := range reasons {
		if reason == want {
			return true
		}
	}
	return false
}

func approveBusiness(t *testing.T, s *testServer, number, given, family, turnover string, selections any) Application {
	t.Helper()
	s.addCivilRecord(number, given+" "+family)
	profile := individualWith(number, given, family)
	profile["annual_turnover"] = turnover
	draft := createDraftWithSelections(t, s, profile, selections)
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
	approveRec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, approveRec, http.StatusOK)
	app := decodeApp(t, approveRec)
	if app.State != StateCompleted || app.Taxpayer == nil || app.Party == "" {
		t.Fatalf("approved business = %+v", app)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM taxpayer WHERE party = $1 AND tin = $2 AND status = 'active'`, app.Party, app.Taxpayer.TIN); got != 1 {
		t.Fatalf("fresh taxpayer binding rows = %d, want 1", got)
	}
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, draft.Reference); got != StateCompleted {
		t.Fatalf("fresh application state = %q, want completed", got)
	}
	return app
}

func decodeEvaluation(t *testing.T, body []byte) TaxChoiceEvaluation {
	t.Helper()
	var eval TaxChoiceEvaluation
	if err := json.Unmarshal(body, &eval); err != nil {
		t.Fatalf("decode evaluation: %v", err)
	}
	return eval
}

func TestR7aVATEligibilityThresholdsOnboardingAndLaterRequests(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	cases := []struct {
		name      string
		turnover  string
		outcome   string
		reason    string
		voluntary bool
	}{
		{name: "below voluntary", turnover: "99999.99", outcome: "refused", reason: "turnover_below_voluntary_threshold"},
		{name: "voluntary band", turnover: "100000", outcome: "voluntary_only", reason: "voluntary_election_required", voluntary: true},
		{name: "direct band", turnover: "500000", outcome: "directly_eligible", reason: "turnover_at_or_above_direct_threshold"},
	}
	for _, tc := range cases {
		t.Run("onboarding/"+tc.name, func(t *testing.T) {
			t.Parallel()
			profile := validIndividual()
			profile["annual_turnover"] = tc.turnover
			draft := createDraft(t, s, tokenOwner, "individual", "full", profile)
			rec := s.request(t, tokenOwner, http.MethodPost,
				"/api/v1/registrations/"+draft.Reference+"/selections/evaluate",
				mustJSON(t, map[string]any{"selections": []any{map[string]any{"type": "vat"}}}), "")
			assertStatus(t, rec, http.StatusOK)
			eval := decodeEvaluation(t, rec.Body.Bytes())
			if eval.PackVersion != "EXAMPLE-1" || eval.Context != "onboarding" || len(eval.Eligibility) != 1 {
				t.Fatalf("evaluation = %+v", eval)
			}
			decision := eval.Eligibility[0]
			if decision.Type != "vat" || decision.Outcome != tc.outcome || decision.RuleID != "tax.vat" ||
				decision.PackVersion != "EXAMPLE-1" || !evalHasReason(decision.Reasons, tc.reason) ||
				decision.VoluntaryRequired != tc.voluntary || decision.RequestedStart != "on_completion" {
				t.Fatalf("decision = %+v", decision)
			}
			if got := scalarInt(t, s.store,
				`SELECT count(*) FROM audit_record WHERE action = 'protected_read' AND actor = 'principal-owner' AND target = $1 AND reason = 'tax_choice_evaluation'`,
				draft.Reference); got != 1 {
				t.Fatalf("onboarding evaluation audit rows = %d, want 1", got)
			}
			if got := scalarInt(t, s.store,
				`SELECT count(*) FROM party_application WHERE reference = $1 AND jsonb_array_length(selections) = 0`, draft.Reference); got != 1 {
				t.Fatalf("evaluation wrote stored selections rows = %d, want 1", got)
			}
		})
	}

	stored := createDraftWithSelections(t, s, validIndividual(),
		[]any{map[string]any{"type": "vat", "voluntary": true}})
	storedRec := s.request(t, tokenOwner, http.MethodPost,
		"/api/v1/registrations/"+stored.Reference+"/selections/evaluate", "{}", "")
	assertStatus(t, storedRec, http.StatusOK)
	storedEval := decodeEvaluation(t, storedRec.Body.Bytes())
	if len(storedEval.Eligibility) != 1 || storedEval.Eligibility[0].Outcome != "voluntary_only" ||
		!evalHasReason(storedEval.Eligibility[0].Reasons, "voluntary_election_required") {
		t.Fatalf("stored selection evaluation = %+v", storedEval)
	}
	if got := scalarString(t, s.store,
		`SELECT (selections->0->>'type') || ':' || (selections->0->>'requested_start') FROM party_application WHERE reference = $1`,
		stored.Reference); got != "vat:on_completion" {
		t.Fatalf("fresh stored onboarding selection = %q", got)
	}

	laterCases := []struct {
		name     string
		number   string
		given    string
		family   string
		turnover string
		outcome  string
		reason   string
	}{
		{name: "below voluntary", number: "000000031", given: "Alice", family: "Alpha", turnover: "99999.99", outcome: "refused", reason: "turnover_below_voluntary_threshold"},
		{name: "voluntary band", number: "000000032", given: "Brian", family: "Bravo", turnover: "100000", outcome: "voluntary_only", reason: "voluntary_election_required"},
		{name: "direct band", number: "000000033", given: "Cara", family: "Charlie", turnover: "500000", outcome: "directly_eligible", reason: "turnover_at_or_above_direct_threshold"},
	}
	for _, tc := range laterCases {
		t.Run("later/"+tc.name, func(t *testing.T) {
			t.Parallel()
			app := approveBusiness(t, s, tc.number, tc.given, tc.family, tc.turnover, []any{})
			rec := s.request(t, tokenOwner, http.MethodPost, "/api/v1/taxpayers/"+app.Taxpayer.TIN+"/tax-types/evaluate",
				mustJSON(t, map[string]any{"selections": []any{map[string]any{"type": "vat"}}}), "")
			assertStatus(t, rec, http.StatusOK)
			eval := decodeEvaluation(t, rec.Body.Bytes())
			if eval.PackVersion != "EXAMPLE-1" || eval.Context != "later" || len(eval.Eligibility) != 1 {
				t.Fatalf("later evaluation = %+v", eval)
			}
			decision := eval.Eligibility[0]
			if decision.Outcome != tc.outcome || decision.RuleID != "tax.vat" ||
				!evalHasReason(decision.Reasons, tc.reason) || decision.RequestedStart != "2026-12-15" {
				t.Fatalf("later decision = %+v", decision)
			}
			if got := scalarInt(t, s.store,
				`SELECT count(*) FROM audit_record WHERE action = 'protected_read' AND actor = 'principal-owner' AND target = $1 AND reason = 'tax_choice_evaluation'`,
				app.Party); got != 1 {
				t.Fatalf("later evaluation audit rows = %d, want 1", got)
			}
		})
	}
}

func TestR7aPayeCustomsAndResidentWithoutBusiness(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)

	noEmployees := validIndividual()
	noEmployees["employee_count"] = 0
	draft := createDraft(t, s, tokenOwner, "individual", "full", noEmployees)
	rec := s.request(t, tokenOwner, http.MethodPost,
		"/api/v1/registrations/"+draft.Reference+"/selections/evaluate",
		mustJSON(t, map[string]any{"selections": []any{map[string]any{"type": "paye"}}}), "")
	assertStatus(t, rec, http.StatusOK)
	eval := decodeEvaluation(t, rec.Body.Bytes())
	if len(eval.Eligibility) != 1 || eval.Eligibility[0].Outcome != "refused" ||
		!evalHasReason(eval.Eligibility[0].Reasons, "no_employees") {
		t.Fatalf("PAYE no employees evaluation = %+v", eval)
	}
	before := scalarInt(t, s.store, `SELECT count(*) FROM party_application`)
	payeRejected := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts",
		selectionDraftBody(t, "individual", "full", noEmployees, []any{map[string]any{"type": "paye"}}), "")
	assertStatus(t, payeRejected, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, payeRejected).Errors, "/selections/0"); !ok ||
		issue.Reason != "refused" || !strings.Contains(issue.Detail, "no_employees") {
		t.Fatalf("PAYE rejected selection errors = %+v", decodeProblem(t, payeRejected).Errors)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party_application`); got != before {
		t.Fatalf("rejected PAYE draft rows = %d, want %d", got, before)
	}

	withEmployees := validIndividual()
	withEmployees["employee_count"] = 1
	payeDraft := createDraft(t, s, tokenOwner, "individual", "full", withEmployees)
	payeRec := s.request(t, tokenOwner, http.MethodPost,
		"/api/v1/registrations/"+payeDraft.Reference+"/selections/evaluate",
		mustJSON(t, map[string]any{"selections": []any{map[string]any{"type": "paye"}}}), "")
	assertStatus(t, payeRec, http.StatusOK)
	if got := decodeEvaluation(t, payeRec.Body.Bytes()); len(got.Eligibility) != 1 ||
		got.Eligibility[0].Outcome != "directly_eligible" ||
		!evalHasReason(got.Eligibility[0].Reasons, "employees_present") {
		t.Fatalf("PAYE with employees evaluation = %+v", got)
	}

	noTrade := validIndividual()
	noTrade["import_intent"] = false
	noTrade["export_intent"] = false
	customsDraft := createDraft(t, s, tokenOwner, "individual", "full", noTrade)
	customsRec := s.request(t, tokenOwner, http.MethodPost,
		"/api/v1/registrations/"+customsDraft.Reference+"/selections/evaluate",
		mustJSON(t, map[string]any{"selections": []any{map[string]any{"type": "customs_excise"}}}), "")
	assertStatus(t, customsRec, http.StatusOK)
	customsEval := decodeEvaluation(t, customsRec.Body.Bytes())
	if len(customsEval.Eligibility) != 1 || customsEval.Eligibility[0].Outcome != "refused" ||
		!evalHasReason(customsEval.Eligibility[0].Reasons, "no_trade_intent") {
		t.Fatalf("customs no intent evaluation = %+v", customsEval)
	}
	before = scalarInt(t, s.store, `SELECT count(*) FROM party_application`)
	customsRejected := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts",
		selectionDraftBody(t, "individual", "full", noTrade, []any{map[string]any{"type": "customs_excise"}}), "")
	assertStatus(t, customsRejected, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, customsRejected).Errors, "/selections/0"); !ok ||
		issue.Reason != "refused" || !strings.Contains(issue.Detail, "no_trade_intent") {
		t.Fatalf("customs rejected selection errors = %+v", decodeProblem(t, customsRejected).Errors)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party_application`); got != before {
		t.Fatalf("rejected customs draft rows = %d, want %d", got, before)
	}
	withTrade := validIndividual()
	withTrade["import_intent"] = false
	withTrade["export_intent"] = true
	tradeDraft := createDraft(t, s, tokenOwner, "individual", "full", withTrade)
	tradeRec := s.request(t, tokenOwner, http.MethodPost,
		"/api/v1/registrations/"+tradeDraft.Reference+"/selections/evaluate",
		mustJSON(t, map[string]any{"selections": []any{map[string]any{"type": "customs_excise"}}}), "")
	assertStatus(t, tradeRec, http.StatusOK)
	if got := decodeEvaluation(t, tradeRec.Body.Bytes()); len(got.Eligibility) != 1 ||
		got.Eligibility[0].Outcome != "directly_eligible" ||
		!evalHasReason(got.Eligibility[0].Reasons, "trade_intent") {
		t.Fatalf("customs with intent evaluation = %+v", got)
	}

	s.addCivilRecord("000000041", "Dina Delta")
	resident := individualWith("000000041", "Dina", "Delta")
	resident["economic_activity"] = false
	delete(resident, "primary_sector")
	resident["annual_turnover"] = "0.00"
	resident["employee_count"] = 0
	resident["import_intent"] = false
	resident["export_intent"] = false
	incomeDraft := createDraftWithSelections(t, s, resident,
		[]any{map[string]any{"type": "income_tax"}})
	if len(incomeDraft.Selections) != 1 || incomeDraft.Selections[0].Type != "income_tax" ||
		incomeDraft.Selections[0].RequestedStart != "on_completion" {
		t.Fatalf("resident income selection = %+v", incomeDraft.Selections)
	}
	if len(incomeDraft.Eligibility) != 1 || incomeDraft.Eligibility[0].Outcome != "directly_eligible" ||
		!evalHasReason(incomeDraft.Eligibility[0].Reasons, "resident") {
		t.Fatalf("resident income eligibility = %+v", incomeDraft.Eligibility)
	}
	if got := scalarString(t, s.store,
		`SELECT selections->0->>'type' FROM party_application WHERE reference = $1`, incomeDraft.Reference); got != "income_tax" {
		t.Fatalf("fresh resident selection = %q", got)
	}
	storedRec := s.request(t, tokenOwner, http.MethodPost,
		"/api/v1/registrations/"+incomeDraft.Reference+"/selections/evaluate", "{}", "")
	assertStatus(t, storedRec, http.StatusOK)
	if got := decodeEvaluation(t, storedRec.Body.Bytes()); len(got.Eligibility) != 1 ||
		got.Eligibility[0].Outcome != "directly_eligible" {
		t.Fatalf("stored resident income evaluation = %+v", got)
	}
	assertStatus(t, submitDraft(t, s, tokenOwner, incomeDraft.Reference, 1, ""), http.StatusOK)
	approveRec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(incomeDraft.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, approveRec, http.StatusOK)
	approved := decodeApp(t, approveRec)
	laterRec := s.request(t, tokenOwner, http.MethodPost, "/api/v1/taxpayers/"+approved.Taxpayer.TIN+"/tax-types/evaluate",
		mustJSON(t, map[string]any{"selections": []any{map[string]any{"type": "income_tax"}}}), "")
	assertStatus(t, laterRec, http.StatusOK)
	if got := decodeEvaluation(t, laterRec.Body.Bytes()); len(got.Eligibility) != 1 ||
		got.Eligibility[0].Outcome != "directly_eligible" ||
		!evalHasReason(got.Eligibility[0].Reasons, "resident") {
		t.Fatalf("later income evaluation = %+v", got)
	}
}

func TestR7aAmendmentRechecksAffectedRegistrations(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	e2mForceReview(s)
	selections := []any{
		map[string]any{"type": "vat", "voluntary": true},
		map[string]any{"type": "paye"},
		map[string]any{"type": "customs_excise"},
	}
	approved := approveBusiness(t, s, "000000051", "Evelyn", "Echo", "100000", selections)
	if got := scalarInt(t, s.store,
		`SELECT jsonb_array_length(selections) FROM party_application WHERE reference = (SELECT application FROM party WHERE reference = $1)`,
		approved.Party); got != 3 {
		t.Fatalf("fresh original selections = %d, want 3", got)
	}

	amendProfile := func(turnover string, employees int, export bool) map[string]any {
		p := individualWith("000000051", "Evelyn", "Echo")
		p["annual_turnover"] = turnover
		p["employee_count"] = employees
		p["import_intent"] = false
		p["export_intent"] = export
		return p
	}
	invalidCases := []struct {
		name   string
		body   map[string]any
		detail string
	}{
		{
			name: "turnover invalidates VAT",
			body: map[string]any{
				"kind": "individual", "purpose": PurposeProfileAmendment,
				"profile": amendProfile("50000.00", 2, true),
			},
			detail: "vat",
		},
		{
			name: "employees invalidates PAYE",
			body: map[string]any{
				"kind": "individual", "purpose": PurposeProfileAmendment,
				"profile": amendProfile("200000.00", 0, true),
			},
			detail: "paye",
		},
		{
			name: "trade intent invalidates customs",
			body: map[string]any{
				"kind": "individual", "purpose": PurposeProfileAmendment,
				"profile": amendProfile("200000.00", 2, false),
			},
			detail: "customs_excise",
		},
	}
	for _, tc := range invalidCases {
		rec := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts", mustJSON(t, tc.body), "")
		assertStatus(t, rec, http.StatusUnprocessableEntity)
		issue, ok := findIssue(decodeProblem(t, rec).Errors, "/profile")
		if !ok || issue.Reason != "invalidates_registration" || !strings.Contains(issue.Detail, tc.detail) {
			t.Fatalf("%s errors = %+v", tc.name, decodeProblem(t, rec).Errors)
		}
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party_application WHERE purpose = 'profile_amendment'`); got != 0 {
		t.Fatalf("invalid amendments stored = %d, want 0", got)
	}
	if got := scalarInt(t, s.store, `SELECT revision FROM party WHERE reference = $1`, approved.Party); got != 1 {
		t.Fatalf("party revision after invalid amendments = %d, want 1", got)
	}

	validBody := func() map[string]any {
		return map[string]any{
			"kind": "individual", "purpose": PurposeProfileAmendment,
			"profile": amendProfile("200000.00", 2, true),
		}
	}
	createAmendmentDraft := func() party.Draft {
		rec := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts", mustJSON(t, validBody()), "")
		assertStatus(t, rec, http.StatusCreated)
		var draft party.Draft
		if err := json.Unmarshal(rec.Body.Bytes(), &draft); err != nil {
			t.Fatalf("decode amendment draft: %v", err)
		}
		if len(draft.Selections) != 0 {
			t.Fatalf("amendment reapplied selections: %+v", draft.Selections)
		}
		return draft
	}

	submitDraftApp := createAmendmentDraft()
	if got := scalarInt(t, s.store, `SELECT jsonb_array_length(selections) FROM party_application WHERE reference = $1`, submitDraftApp.Reference); got != 0 {
		t.Fatalf("fresh amendment selections = %d, want 0", got)
	}
	if _, err := s.store.Exec(t.Context(),
		`UPDATE party_application_version SET profile = jsonb_set(profile, '{annual_turnover}', '"50000.00"')
		 WHERE application = $1 AND revision = 1`, submitDraftApp.Reference); err != nil {
		t.Fatalf("tamper amendment profile for submission: %v", err)
	}
	submitRec := submitDraft(t, s, tokenOwner, submitDraftApp.Reference, 1, "")
	assertStatus(t, submitRec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, submitRec).Errors, "/profile"); !ok || issue.Reason != "invalidates_registration" {
		t.Fatalf("submit invalidating amendment errors = %+v", decodeProblem(t, submitRec).Errors)
	}
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, submitDraftApp.Reference); got != StateDraft {
		t.Fatalf("state after refused submit = %q, want draft", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'application_submitted'`, submitDraftApp.Reference); got != 0 {
		t.Fatalf("refused submit history rows = %d, want 0", got)
	}

	approveDraftApp := createAmendmentDraft()
	assertStatus(t, submitDraft(t, s, tokenOwner, approveDraftApp.Reference, 1, ""), http.StatusOK)
	if _, err := s.store.Exec(t.Context(),
		`UPDATE party_application_version SET profile = jsonb_set(profile, '{annual_turnover}', '"50000.00"')
		 WHERE application = $1 AND revision = 1`, approveDraftApp.Reference); err != nil {
		t.Fatalf("tamper amendment profile for approval: %v", err)
	}
	approveRec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(approveDraftApp.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, approveRec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, approveRec).Errors, "/profile"); !ok || issue.Reason != "invalidates_registration" {
		t.Fatalf("approve invalidating amendment errors = %+v", decodeProblem(t, approveRec).Errors)
	}
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, approveDraftApp.Reference); got != StateSubmitted {
		t.Fatalf("state after refused approval = %q, want submitted", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM registration_decision WHERE target = $1 AND action = 'approved'`, approveDraftApp.Reference); got != 0 {
		t.Fatalf("refused approval decision rows = %d, want 0", got)
	}
	if got := scalarInt(t, s.store, `SELECT revision FROM party WHERE reference = $1`, approved.Party); got != 1 {
		t.Fatalf("party revision after refused approval = %d, want 1", got)
	}

	reviseDraftApp := createAmendmentDraft()
	reviseProfile := amendProfile("50000.00", 2, true)
	reviseRec := s.request(t, tokenOwner, http.MethodPost, revisePath(reviseDraftApp.Reference),
		mustJSON(t, map[string]any{"revision": 1, "reason": "change economics", "profile": reviseProfile}), "")
	assertStatus(t, reviseRec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, reviseRec).Errors, "/profile"); !ok || issue.Reason != "invalidates_registration" {
		t.Fatalf("revise invalidating amendment errors = %+v", decodeProblem(t, reviseRec).Errors)
	}
	if got := scalarString(t, s.store,
		`SELECT a.revision::text || ':' || (v.profile->>'annual_turnover') FROM party_application a JOIN party_application_version v ON v.application = a.reference AND v.revision = a.revision WHERE a.reference = $1`,
		reviseDraftApp.Reference); got != "1:200000.00" {
		t.Fatalf("amendment after refused revise = %q", got)
	}
	selectionRevise := s.request(t, tokenOwner, http.MethodPost, revisePath(reviseDraftApp.Reference),
		mustJSON(t, map[string]any{
			"revision": 1, "reason": "try selections",
			"profile":    amendProfile("200000.00", 2, true),
			"selections": []any{map[string]any{"type": "income_tax"}},
		}), "")
	assertStatus(t, selectionRevise, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, selectionRevise).Errors, "/selections"); !ok || issue.Reason != "not_allowed" {
		t.Fatalf("amendment revise selections errors = %+v", decodeProblem(t, selectionRevise).Errors)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM taxpayer`); got != 1 {
		t.Fatalf("taxpayer rows after refused amendments = %d, want 1", got)
	}
}

func TestR7aEvaluationAccessValidationAndDefaultChoices(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	draft := createDraft(t, s, tokenOwner, "individual", "full", validIndividual())
	evalRec := s.request(t, tokenOwner, http.MethodPost,
		"/api/v1/registrations/"+draft.Reference+"/selections/evaluate", "{}", "")
	assertStatus(t, evalRec, http.StatusOK)
	eval := decodeEvaluation(t, evalRec.Body.Bytes())
	if len(eval.Eligibility) != 4 {
		t.Fatalf("default onboarding decisions = %+v", eval.Eligibility)
	}
	outcomes := map[string]string{}
	for _, decision := range eval.Eligibility {
		outcomes[decision.Type] = decision.Outcome
	}
	if outcomes["income_tax"] != "directly_eligible" || outcomes["vat"] != "voluntary_only" ||
		outcomes["paye"] != "directly_eligible" || outcomes["customs_excise"] != "directly_eligible" {
		t.Fatalf("default onboarding outcomes = %+v", outcomes)
	}

	assertStatus(t, s.request(t, tokenOwner, http.MethodPost,
		"/api/v1/registrations/draft-absent/selections/evaluate", "{}", ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenOther, http.MethodPost,
		"/api/v1/registrations/"+draft.Reference+"/selections/evaluate", "{}", ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenMakerB, http.MethodPost,
		"/api/v1/registrations/"+draft.Reference+"/selections/evaluate", "{}", ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost,
		"/api/v1/registrations/"+draft.Reference+"/selections/evaluate", "{}", ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenAuditorA, http.MethodPost,
		"/api/v1/registrations/"+draft.Reference+"/selections/evaluate", "{}", ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenOwner, http.MethodGet,
		"/api/v1/registrations/"+draft.Reference+"/selections/evaluate", "", ""), http.StatusMethodNotAllowed)

	shapeCases := []struct {
		selections any
		pointer    string
		reason     string
	}{
		{selections: []any{map[string]any{"type": "stamp_duty"}}, pointer: "/selections/0/type", reason: "unknown_code"},
		{selections: []any{map[string]any{"type": "income_tax"}, map[string]any{"type": "income_tax"}}, pointer: "/selections/1/type", reason: "duplicate"},
		{selections: []any{map[string]any{"voluntary": false}}, pointer: "/selections/0/type", reason: "missing"},
		{selections: []any{map[string]any{"type": "income_tax", "requested_start": strings.Repeat("x", 41)}}, pointer: "/selections/0/requested_start", reason: "too_long"},
	}
	for _, tc := range shapeCases {
		rec := s.request(t, tokenOwner, http.MethodPost,
			"/api/v1/registrations/"+draft.Reference+"/selections/evaluate",
			mustJSON(t, map[string]any{"selections": tc.selections}), "")
		assertStatus(t, rec, http.StatusUnprocessableEntity)
		if issue, ok := findIssue(decodeProblem(t, rec).Errors, tc.pointer); !ok || issue.Reason != tc.reason {
			t.Fatalf("shape errors = %+v, want %s at %s", decodeProblem(t, rec).Errors, tc.reason, tc.pointer)
		}
	}

	lightProfile := validIndividual()
	delete(lightProfile, "annual_turnover")
	delete(lightProfile, "employee_count")
	delete(lightProfile, "expected_refund")
	delete(lightProfile, "bank_reference")
	lightDraft := createDraft(t, s, tokenOwner, "individual", "light", lightProfile)
	lightSelection := s.request(t, tokenOwner, http.MethodPost,
		"/api/v1/registrations/"+lightDraft.Reference+"/selections/evaluate",
		mustJSON(t, map[string]any{"selections": []any{map[string]any{"type": "income_tax"}}}), "")
	assertStatus(t, lightSelection, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, lightSelection).Errors, "/selections"); !ok || issue.Reason != "not_allowed" {
		t.Fatalf("light selection evaluation errors = %+v", decodeProblem(t, lightSelection).Errors)
	}
	lightDefault := s.request(t, tokenOwner, http.MethodPost,
		"/api/v1/registrations/"+lightDraft.Reference+"/selections/evaluate", "{}", "")
	assertStatus(t, lightDefault, http.StatusOK)
	if got := decodeEvaluation(t, lightDefault.Body.Bytes()); len(got.Eligibility) != 0 {
		t.Fatalf("light default evaluation = %+v", got)
	}

	app := approveBusiness(t, s, "000000061", "Frank", "Foxtrot", "500000", []any{})
	tin := app.Taxpayer.TIN
	laterDefault := s.request(t, tokenOwner, http.MethodPost, "/api/v1/taxpayers/"+tin+"/tax-types/evaluate", "{}", "")
	assertStatus(t, laterDefault, http.StatusOK)
	laterEval := decodeEvaluation(t, laterDefault.Body.Bytes())
	if laterEval.Context != "later" || len(laterEval.Eligibility) != 4 {
		t.Fatalf("later default evaluation = %+v", laterEval)
	}
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost,
		"/api/v1/taxpayers/"+tin+"/tax-types/evaluate",
		mustJSON(t, map[string]any{"selections": []any{map[string]any{"type": "vat"}}}), ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		"/api/v1/taxpayers/"+tin+"/tax-types/evaluate", "{}", ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost,
		"/api/v1/taxpayers/"+tin+"/tax-types/evaluate", "{}", ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenAuditorA, http.MethodPost,
		"/api/v1/taxpayers/"+tin+"/tax-types/evaluate", "{}", ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenMakerB, http.MethodPost,
		"/api/v1/taxpayers/"+tin+"/tax-types/evaluate", "{}", ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenOther, http.MethodPost,
		"/api/v1/taxpayers/"+tin+"/tax-types/evaluate", "{}", ""), http.StatusForbidden)
	assertStatus(t, s.request(t, tokenMakerBadOffice, http.MethodPost,
		"/api/v1/taxpayers/"+tin+"/tax-types/evaluate", "{}", ""), http.StatusForbidden)
	assertStatus(t, s.request(t, tokenOwner, http.MethodGet,
		"/api/v1/taxpayers/"+tin+"/tax-types/evaluate", "", ""), http.StatusMethodNotAllowed)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost,
		"/api/v1/taxpayers/123/tax-types/evaluate", "{}", ""), http.StatusUnprocessableEntity)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost,
		"/api/v1/taxpayers/000000024/tax-types/evaluate", "{}", ""), http.StatusNotFound)
	unknownSelection := s.request(t, tokenOwner, http.MethodPost, "/api/v1/taxpayers/"+tin+"/tax-types/evaluate",
		mustJSON(t, map[string]any{"selections": []any{map[string]any{"type": "stamp_duty"}}}), "")
	assertStatus(t, unknownSelection, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, unknownSelection).Errors, "/selections/0/type"); !ok || issue.Reason != "unknown_code" {
		t.Fatalf("later unknown selection errors = %+v", decodeProblem(t, unknownSelection).Errors)
	}
	backdated := s.request(t, tokenOwner, http.MethodPost, "/api/v1/taxpayers/"+tin+"/tax-types/evaluate",
		mustJSON(t, map[string]any{"selections": []any{map[string]any{"type": "vat", "requested_start": "2026-12-14"}}}), "")
	assertStatus(t, backdated, http.StatusOK)
	if got := decodeEvaluation(t, backdated.Body.Bytes()); len(got.Eligibility) != 1 ||
		got.Eligibility[0].Outcome != "refused" ||
		!evalHasReason(got.Eligibility[0].Reasons, "backdated_start") {
		t.Fatalf("backdated evaluation = %+v", got)
	}

	direct := NewHandler(s.svc)
	for _, path := range []string{
		"/api/v1/registrations/" + draft.Reference + "/selections/evaluate",
		"/api/v1/taxpayers/" + tin + "/tax-types/evaluate",
	} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader("{}"))
		rec := httptest.NewRecorder()
		direct.ServeHTTP(rec, req)
		assertStatus(t, rec, http.StatusUnauthorized)
	}
	if _, err := s.svc.EvaluateTaxChoices(t.Context(), auth.Principal{}, "req-empty-selection", tin,
		EvaluateSelectionsRequest{}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("empty actor evaluation error = %v, want forbidden", err)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record WHERE action = 'refusal' AND request_id = 'req-empty-selection' AND target = 'tax-choice-evaluation' AND reason = 'forbidden'`); got != 1 {
		t.Fatalf("empty actor refusal audit rows = %d, want 1", got)
	}
}
