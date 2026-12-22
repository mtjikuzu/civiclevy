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
	return approveBusinessWithEvidence(t, s, number, given, family, turnover, selections, turnoverProof)
}

func approveBusinessWithEvidence(t *testing.T, s *testServer, number, given, family, turnover string, selections any, proofs ...string) Application {
	t.Helper()
	s.addCivilRecord(number, given+" "+family)
	profile := individualWith(number, given, family)
	profile["annual_turnover"] = turnover
	draft := createDraftWithSelections(t, s, profile, selections)
	for _, proof := range proofs {
		verifiedProof(t, s, draft.Reference, proof)
	}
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

type r7aOnboardingVATCase struct {
	name      string
	turnover  string
	outcome   string
	reason    string
	voluntary bool
}

type r7aLaterVATCase struct {
	name     string
	number   string
	given    string
	family   string
	turnover string
	outcome  string
	reason   string
}

const r7aProtectedReadAuditSQL = `SELECT count(*) FROM audit_record WHERE action = 'protected_read' AND actor = 'principal-owner' AND target = $1 AND reason = 'tax_choice_evaluation'`

func r7aSelectionBody(t *testing.T, selectionType string) string {
	t.Helper()
	return mustJSON(t, map[string]any{"selections": []any{map[string]any{"type": selectionType}}})
}

func r7aEvaluateOnboarding(t *testing.T, s *testServer, ref, body string) *httptest.ResponseRecorder {
	t.Helper()
	return s.request(t, tokenOwner, http.MethodPost, "/api/v1/registrations/"+ref+"/selections/evaluate", body, "")
}

func r7aEvaluateSelection(t *testing.T, s *testServer, ref, selectionType string) TaxChoiceEvaluation {
	t.Helper()
	rec := r7aEvaluateOnboarding(t, s, ref, r7aSelectionBody(t, selectionType))
	assertStatus(t, rec, http.StatusOK)
	return decodeEvaluation(t, rec.Body.Bytes())
}

// r7aAssertSingleDecision checks that eval holds exactly one decision with the
// given outcome and, when reason is not empty, that it carries that reason.
func r7aAssertSingleDecision(t *testing.T, label string, eval TaxChoiceEvaluation, outcome, reason string) {
	t.Helper()
	if len(eval.Eligibility) != 1 || eval.Eligibility[0].Outcome != outcome {
		t.Fatalf("%s = %+v", label, eval)
	}
	if reason != "" && !evalHasReason(eval.Eligibility[0].Reasons, reason) {
		t.Fatalf("%s = %+v", label, eval)
	}
}

func r7aRunOnboardingVATCase(t *testing.T, s *testServer, tc r7aOnboardingVATCase) {
	t.Helper()
	profile := validIndividual()
	profile["annual_turnover"] = tc.turnover
	draft := createDraft(t, s, tokenOwner, "individual", "full", profile)
	eval := r7aEvaluateSelection(t, s, draft.Reference, "vat")
	if eval.PackVersion != "EXAMPLE-1" || eval.Context != "onboarding" || len(eval.Eligibility) != 1 {
		t.Fatalf("evaluation = %+v", eval)
	}
	decision := eval.Eligibility[0]
	assertVATProofList(t, decision.Outcome, decision.RequiredEvidence)
	if decision.Type != "vat" || decision.Outcome != tc.outcome || decision.RuleID != "tax.vat" ||
		decision.PackVersion != "EXAMPLE-1" || !evalHasReason(decision.Reasons, tc.reason) ||
		decision.VoluntaryRequired != tc.voluntary || decision.RequestedStart != "on_completion" {
		t.Fatalf("decision = %+v", decision)
	}
	if got := scalarInt(t, s.store, r7aProtectedReadAuditSQL, draft.Reference); got != 1 {
		t.Fatalf("onboarding evaluation audit rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM party_application WHERE reference = $1 AND jsonb_array_length(selections) = 0`, draft.Reference); got != 1 {
		t.Fatalf("evaluation wrote stored selections rows = %d, want 1", got)
	}
}

func r7aAssertStoredVoluntaryVAT(t *testing.T, s *testServer) {
	t.Helper()
	stored := createDraftWithSelections(t, s, validIndividual(),
		[]any{map[string]any{"type": "vat", "voluntary": true}})
	storedRec := r7aEvaluateOnboarding(t, s, stored.Reference, "{}")
	assertStatus(t, storedRec, http.StatusOK)
	storedEval := decodeEvaluation(t, storedRec.Body.Bytes())
	r7aAssertSingleDecision(t, "stored selection evaluation", storedEval, "voluntary_only", "voluntary_election_required")
	if got := scalarString(t, s.store,
		`SELECT (selections->0->>'type') || ':' || (selections->0->>'requested_start') FROM party_application WHERE reference = $1`,
		stored.Reference); got != "vat:on_completion" {
		t.Fatalf("fresh stored onboarding selection = %q", got)
	}
}

func r7aRunLaterVATCase(t *testing.T, s *testServer, tc r7aLaterVATCase) {
	t.Helper()
	app := approveBusiness(t, s, tc.number, tc.given, tc.family, tc.turnover, []any{})
	rec := s.request(t, tokenOwner, http.MethodPost, "/api/v1/taxpayers/"+app.Taxpayer.TIN+"/tax-types/evaluate",
		r7aSelectionBody(t, "vat"), "")
	assertStatus(t, rec, http.StatusOK)
	eval := decodeEvaluation(t, rec.Body.Bytes())
	if eval.PackVersion != "EXAMPLE-1" || eval.Context != "later" || len(eval.Eligibility) != 1 {
		t.Fatalf("later evaluation = %+v", eval)
	}
	decision := eval.Eligibility[0]
	assertVATProofList(t, decision.Outcome, decision.RequiredEvidence)
	if decision.Outcome != tc.outcome || decision.RuleID != "tax.vat" ||
		!evalHasReason(decision.Reasons, tc.reason) || decision.RequestedStart != "2026-12-15" {
		t.Fatalf("later decision = %+v", decision)
	}
	if got := scalarInt(t, s.store, r7aProtectedReadAuditSQL, app.Party); got != 1 {
		t.Fatalf("later evaluation audit rows = %d, want 1", got)
	}
}

func TestR7aVATEligibilityThresholdsOnboardingAndLaterRequests(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	cases := []r7aOnboardingVATCase{
		{name: "below voluntary", turnover: "99999.99", outcome: "refused", reason: "turnover_below_voluntary_threshold"},
		{name: "voluntary band", turnover: "100000", outcome: "voluntary_only", reason: "voluntary_election_required", voluntary: true},
		{name: "direct band", turnover: "500000", outcome: "directly_eligible", reason: "turnover_at_or_above_direct_threshold"},
	}
	for _, tc := range cases {
		t.Run("onboarding/"+tc.name, func(t *testing.T) {
			t.Parallel()
			r7aRunOnboardingVATCase(t, newTestServer(t), tc)
		})
	}

	r7aAssertStoredVoluntaryVAT(t, s)

	laterCases := []r7aLaterVATCase{
		{name: "below voluntary", number: "000000031", given: "Alice", family: "Alpha", turnover: "99999.99", outcome: "refused", reason: "turnover_below_voluntary_threshold"},
		{name: "voluntary band", number: "000000032", given: "Brian", family: "Bravo", turnover: "100000", outcome: "voluntary_only", reason: "voluntary_election_required"},
		{name: "direct band", number: "000000033", given: "Cara", family: "Charlie", turnover: "500000", outcome: "directly_eligible", reason: "turnover_at_or_above_direct_threshold"},
	}
	for _, tc := range laterCases {
		t.Run("later/"+tc.name, func(t *testing.T) {
			t.Parallel()
			r7aRunLaterVATCase(t, newTestServer(t), tc)
		})
	}
}

// r7aAssertRejectedSelection checks that a draft carrying a refused selection
// is rejected with a detail naming the reason and stores no application row.
func r7aAssertRejectedSelection(t *testing.T, s *testServer, label string, profile map[string]any, selectionType, detail string) {
	t.Helper()
	before := scalarInt(t, s.store, `SELECT count(*) FROM party_application`)
	rejected := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts",
		selectionDraftBody(t, "individual", "full", profile, []any{map[string]any{"type": selectionType}}), "")
	assertStatus(t, rejected, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, rejected).Errors, "/selections/0"); !ok ||
		issue.Reason != "refused" || !strings.Contains(issue.Detail, detail) {
		t.Fatalf("%s rejected selection errors = %+v", label, decodeProblem(t, rejected).Errors)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party_application`); got != before {
		t.Fatalf("rejected %s draft rows = %d, want %d", label, got, before)
	}
}

func r7aAssertPayeSelections(t *testing.T, s *testServer) {
	t.Helper()
	noEmployees := validIndividual()
	noEmployees["employee_count"] = 0
	draft := createDraft(t, s, tokenOwner, "individual", "full", noEmployees)
	r7aAssertSingleDecision(t, "PAYE no employees evaluation",
		r7aEvaluateSelection(t, s, draft.Reference, "paye"), "refused", "no_employees")
	r7aAssertRejectedSelection(t, s, "PAYE", noEmployees, "paye", "no_employees")

	s = newTestServer(t)
	withEmployees := validIndividual()
	withEmployees["employee_count"] = 1
	payeDraft := createDraft(t, s, tokenOwner, "individual", "full", withEmployees)
	r7aAssertSingleDecision(t, "PAYE with employees evaluation",
		r7aEvaluateSelection(t, s, payeDraft.Reference, "paye"), "directly_eligible", "employees_present")
}

func r7aAssertCustomsSelections(t *testing.T, s *testServer) {
	t.Helper()
	noTrade := validIndividual()
	noTrade["import_intent"] = false
	noTrade["export_intent"] = false
	customsDraft := createDraft(t, s, tokenOwner, "individual", "full", noTrade)
	r7aAssertSingleDecision(t, "customs no intent evaluation",
		r7aEvaluateSelection(t, s, customsDraft.Reference, "customs_excise"), "refused", "no_trade_intent")
	r7aAssertRejectedSelection(t, s, "customs", noTrade, "customs_excise", "no_trade_intent")

	s = newTestServer(t)
	withTrade := validIndividual()
	withTrade["import_intent"] = false
	withTrade["export_intent"] = true
	tradeDraft := createDraft(t, s, tokenOwner, "individual", "full", withTrade)
	r7aAssertSingleDecision(t, "customs with intent evaluation",
		r7aEvaluateSelection(t, s, tradeDraft.Reference, "customs_excise"), "directly_eligible", "trade_intent")
}

func r7aAssertResidentWithoutBusiness(t *testing.T, s *testServer) {
	t.Helper()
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
	storedRec := r7aEvaluateOnboarding(t, s, incomeDraft.Reference, "{}")
	assertStatus(t, storedRec, http.StatusOK)
	r7aAssertSingleDecision(t, "stored resident income evaluation",
		decodeEvaluation(t, storedRec.Body.Bytes()), "directly_eligible", "")
	assertStatus(t, submitDraft(t, s, tokenOwner, incomeDraft.Reference, 1, ""), http.StatusOK)
	approveRec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(incomeDraft.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, approveRec, http.StatusOK)
	approved := decodeApp(t, approveRec)
	laterRec := s.request(t, tokenOwner, http.MethodPost, "/api/v1/taxpayers/"+approved.Taxpayer.TIN+"/tax-types/evaluate",
		r7aSelectionBody(t, "income_tax"), "")
	assertStatus(t, laterRec, http.StatusOK)
	r7aAssertSingleDecision(t, "later income evaluation",
		decodeEvaluation(t, laterRec.Body.Bytes()), "directly_eligible", "resident")
}

func TestR7aPayeCustomsAndResidentWithoutBusiness(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	r7aAssertPayeSelections(t, newTestServer(t))
	r7aAssertCustomsSelections(t, newTestServer(t))
	r7aAssertResidentWithoutBusiness(t, s)
}

func r7aAmendProfile(turnover string, employees int, export bool) map[string]any {
	p := individualWith("000000051", "Evelyn", "Echo")
	p["annual_turnover"] = turnover
	p["employee_count"] = employees
	p["import_intent"] = false
	p["export_intent"] = export
	return p
}

func r7aAmendBody(profile map[string]any) map[string]any {
	return map[string]any{"kind": "individual", "purpose": PurposeProfileAmendment, "profile": profile}
}

func r7aAssertInvalidAmendmentsRejected(t *testing.T, s *testServer, partyRef string) {
	t.Helper()
	invalidCases := []struct {
		name   string
		body   map[string]any
		detail string
	}{
		{name: "turnover invalidates VAT", body: r7aAmendBody(r7aAmendProfile("50000.00", 2, true)), detail: "vat"},
		{name: "employees invalidates PAYE", body: r7aAmendBody(r7aAmendProfile("200000.00", 0, true)), detail: "paye"},
		{name: "trade intent invalidates customs", body: r7aAmendBody(r7aAmendProfile("200000.00", 2, false)), detail: "customs_excise"},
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
	if got := scalarInt(t, s.store, `SELECT revision FROM party WHERE reference = $1`, partyRef); got != 1 {
		t.Fatalf("party revision after invalid amendments = %d, want 1", got)
	}
}

func r7aCreateAmendmentDraft(t *testing.T, s *testServer) party.Draft {
	t.Helper()
	rec := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts",
		mustJSON(t, r7aAmendBody(r7aAmendProfile("200000.00", 2, true))), "")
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

func r7aTamperAmendmentTurnover(t *testing.T, s *testServer, ref, purpose string) {
	t.Helper()
	if _, err := s.store.Exec(t.Context(),
		`UPDATE party_application_version SET profile = jsonb_set(profile, '{annual_turnover}', '"50000.00"')
		 WHERE application = $1 AND revision = 1`, ref); err != nil {
		t.Fatalf("tamper amendment profile for %s: %v", purpose, err)
	}
}

func r7aAssertInvalidatesRegistration(t *testing.T, label string, rec *httptest.ResponseRecorder) {
	t.Helper()
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, rec).Errors, "/profile"); !ok || issue.Reason != "invalidates_registration" {
		t.Fatalf("%s invalidating amendment errors = %+v", label, decodeProblem(t, rec).Errors)
	}
}

func r7aAssertSubmitRefused(t *testing.T, s *testServer) {
	t.Helper()
	app := r7aCreateAmendmentDraft(t, s)
	if got := scalarInt(t, s.store, `SELECT jsonb_array_length(selections) FROM party_application WHERE reference = $1`, app.Reference); got != 0 {
		t.Fatalf("fresh amendment selections = %d, want 0", got)
	}
	r7aTamperAmendmentTurnover(t, s, app.Reference, "submission")
	r7aAssertInvalidatesRegistration(t, "submit", submitDraft(t, s, tokenOwner, app.Reference, 1, ""))
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, app.Reference); got != StateDraft {
		t.Fatalf("state after refused submit = %q, want draft", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'application_submitted'`, app.Reference); got != 0 {
		t.Fatalf("refused submit history rows = %d, want 0", got)
	}
}

func r7aAssertApprovalRefused(t *testing.T, s *testServer, partyRef string) {
	t.Helper()
	app := r7aCreateAmendmentDraft(t, s)
	assertStatus(t, submitDraft(t, s, tokenOwner, app.Reference, 1, ""), http.StatusOK)
	r7aTamperAmendmentTurnover(t, s, app.Reference, "approval")
	approveRec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(app.Reference), reviewApproveBody(t, 1), "")
	r7aAssertInvalidatesRegistration(t, "approve", approveRec)
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, app.Reference); got != StateSubmitted {
		t.Fatalf("state after refused approval = %q, want submitted", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM registration_decision WHERE target = $1 AND action = 'approved'`, app.Reference); got != 0 {
		t.Fatalf("refused approval decision rows = %d, want 0", got)
	}
	if got := scalarInt(t, s.store, `SELECT revision FROM party WHERE reference = $1`, partyRef); got != 1 {
		t.Fatalf("party revision after refused approval = %d, want 1", got)
	}
}

func r7aAssertReviseRefused(t *testing.T, s *testServer) {
	t.Helper()
	app := r7aCreateAmendmentDraft(t, s)
	reviseRec := s.request(t, tokenOwner, http.MethodPost, revisePath(app.Reference),
		mustJSON(t, map[string]any{"revision": 1, "reason": "change economics", "profile": r7aAmendProfile("50000.00", 2, true)}), "")
	r7aAssertInvalidatesRegistration(t, "revise", reviseRec)
	if got := scalarString(t, s.store,
		`SELECT a.revision::text || ':' || (v.profile->>'annual_turnover') FROM party_application a JOIN party_application_version v ON v.application = a.reference AND v.revision = a.revision WHERE a.reference = $1`,
		app.Reference); got != "1:200000.00" {
		t.Fatalf("amendment after refused revise = %q", got)
	}
	selectionRevise := s.request(t, tokenOwner, http.MethodPost, revisePath(app.Reference),
		mustJSON(t, map[string]any{
			"revision": 1, "reason": "try selections",
			"profile":    r7aAmendProfile("200000.00", 2, true),
			"selections": []any{map[string]any{"type": "income_tax"}},
		}), "")
	assertStatus(t, selectionRevise, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, selectionRevise).Errors, "/selections"); !ok || issue.Reason != "not_allowed" {
		t.Fatalf("amendment revise selections errors = %+v", decodeProblem(t, selectionRevise).Errors)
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
	r7aAssertInvalidAmendmentsRejected(t, s, approved.Party)
	r7aAssertSubmitRefused(t, s)
	r7aAssertApprovalRefused(t, s, approved.Party)
	r7aAssertReviseRefused(t, s)
	if got := scalarInt(t, s.store, `SELECT count(*) FROM taxpayer`); got != 1 {
		t.Fatalf("taxpayer rows after refused amendments = %d, want 1", got)
	}
}

func r7aAssertStatus(t *testing.T, s *testServer, token, method, path, body string, want int) {
	t.Helper()
	assertStatus(t, s.request(t, token, method, path, body, ""), want)
}

func r7aAssertDefaultOnboardingEvaluation(t *testing.T, s *testServer, ref string) {
	t.Helper()
	evalRec := r7aEvaluateOnboarding(t, s, ref, "{}")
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
}

func r7aAssertOnboardingAccess(t *testing.T, s *testServer, ref string) {
	t.Helper()
	path := "/api/v1/registrations/" + ref + "/selections/evaluate"
	r7aAssertStatus(t, s, tokenOwner, http.MethodPost, "/api/v1/registrations/draft-absent/selections/evaluate", "{}", http.StatusNotFound)
	r7aAssertStatus(t, s, tokenOther, http.MethodPost, path, "{}", http.StatusNotFound)
	r7aAssertStatus(t, s, tokenMakerB, http.MethodPost, path, "{}", http.StatusNotFound)
	r7aAssertStatus(t, s, tokenMakerA, http.MethodPost, path, "{}", http.StatusOK)
	r7aAssertStatus(t, s, tokenAuditorA, http.MethodPost, path, "{}", http.StatusOK)
	r7aAssertStatus(t, s, tokenOwner, http.MethodGet, path, "", http.StatusMethodNotAllowed)
}

func r7aAssertSelectionShapeErrors(t *testing.T, s *testServer, ref string) {
	t.Helper()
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
		rec := r7aEvaluateOnboarding(t, s, ref, mustJSON(t, map[string]any{"selections": tc.selections}))
		assertStatus(t, rec, http.StatusUnprocessableEntity)
		if issue, ok := findIssue(decodeProblem(t, rec).Errors, tc.pointer); !ok || issue.Reason != tc.reason {
			t.Fatalf("shape errors = %+v, want %s at %s", decodeProblem(t, rec).Errors, tc.reason, tc.pointer)
		}
	}
}

func r7aAssertLightProfileEvaluation(t *testing.T, s *testServer) {
	t.Helper()
	lightProfile := validIndividual()
	delete(lightProfile, "annual_turnover")
	delete(lightProfile, "employee_count")
	delete(lightProfile, "expected_refund")
	delete(lightProfile, "bank_reference")
	lightDraft := createDraft(t, s, tokenOwner, "individual", "light", lightProfile)
	lightSelection := r7aEvaluateOnboarding(t, s, lightDraft.Reference, r7aSelectionBody(t, "income_tax"))
	assertStatus(t, lightSelection, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, lightSelection).Errors, "/selections"); !ok || issue.Reason != "not_allowed" {
		t.Fatalf("light selection evaluation errors = %+v", decodeProblem(t, lightSelection).Errors)
	}
	lightDefault := r7aEvaluateOnboarding(t, s, lightDraft.Reference, "{}")
	assertStatus(t, lightDefault, http.StatusOK)
	if got := decodeEvaluation(t, lightDefault.Body.Bytes()); len(got.Eligibility) != 0 {
		t.Fatalf("light default evaluation = %+v", got)
	}
}

func r7aAssertLaterAccess(t *testing.T, s *testServer, tin string) {
	t.Helper()
	path := "/api/v1/taxpayers/" + tin + "/tax-types/evaluate"
	r7aAssertStatus(t, s, tokenOwner, http.MethodPost, path, r7aSelectionBody(t, "vat"), http.StatusOK)
	r7aAssertStatus(t, s, tokenCheckerA, http.MethodPost, path, "{}", http.StatusOK)
	r7aAssertStatus(t, s, tokenMakerA, http.MethodPost, path, "{}", http.StatusOK)
	r7aAssertStatus(t, s, tokenAuditorA, http.MethodPost, path, "{}", http.StatusOK)
	r7aAssertStatus(t, s, tokenMakerB, http.MethodPost, path, "{}", http.StatusNotFound)
	r7aAssertStatus(t, s, tokenOther, http.MethodPost, path, "{}", http.StatusForbidden)
	r7aAssertStatus(t, s, tokenMakerBadOffice, http.MethodPost, path, "{}", http.StatusForbidden)
	r7aAssertStatus(t, s, tokenOwner, http.MethodGet, path, "", http.StatusMethodNotAllowed)
	r7aAssertStatus(t, s, tokenOwner, http.MethodPost, "/api/v1/taxpayers/123/tax-types/evaluate", "{}", http.StatusUnprocessableEntity)
	r7aAssertStatus(t, s, tokenOwner, http.MethodPost, "/api/v1/taxpayers/000000024/tax-types/evaluate", "{}", http.StatusNotFound)
}

func r7aAssertLaterSelectionChecks(t *testing.T, s *testServer, tin string) {
	t.Helper()
	path := "/api/v1/taxpayers/" + tin + "/tax-types/evaluate"
	unknownSelection := s.request(t, tokenOwner, http.MethodPost, path, r7aSelectionBody(t, "stamp_duty"), "")
	assertStatus(t, unknownSelection, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, unknownSelection).Errors, "/selections/0/type"); !ok || issue.Reason != "unknown_code" {
		t.Fatalf("later unknown selection errors = %+v", decodeProblem(t, unknownSelection).Errors)
	}
	backdated := s.request(t, tokenOwner, http.MethodPost, path,
		mustJSON(t, map[string]any{"selections": []any{map[string]any{"type": "vat", "requested_start": "2026-12-14"}}}), "")
	assertStatus(t, backdated, http.StatusOK)
	r7aAssertSingleDecision(t, "backdated evaluation",
		decodeEvaluation(t, backdated.Body.Bytes()), "refused", "backdated_start")
}

func r7aAssertLaterEvaluation(t *testing.T, s *testServer) string {
	t.Helper()
	app := approveBusiness(t, s, "000000061", "Frank", "Foxtrot", "500000", []any{})
	tin := app.Taxpayer.TIN
	laterDefault := s.request(t, tokenOwner, http.MethodPost, "/api/v1/taxpayers/"+tin+"/tax-types/evaluate", "{}", "")
	assertStatus(t, laterDefault, http.StatusOK)
	laterEval := decodeEvaluation(t, laterDefault.Body.Bytes())
	if laterEval.Context != "later" || len(laterEval.Eligibility) != 4 {
		t.Fatalf("later default evaluation = %+v", laterEval)
	}
	r7aAssertLaterAccess(t, s, tin)
	r7aAssertLaterSelectionChecks(t, s, tin)
	return tin
}

func r7aAssertUnauthenticatedAndEmptyActor(t *testing.T, s *testServer, ref, tin string) {
	t.Helper()
	direct := NewHandler(s.svc)
	for _, path := range []string{
		"/api/v1/registrations/" + ref + "/selections/evaluate",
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

func TestR7aEvaluationAccessValidationAndDefaultChoices(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	draft := createDraft(t, s, tokenOwner, "individual", "full", validIndividual())
	r7aAssertDefaultOnboardingEvaluation(t, s, draft.Reference)
	r7aAssertOnboardingAccess(t, s, draft.Reference)
	r7aAssertSelectionShapeErrors(t, s, draft.Reference)
	r7aAssertLightProfileEvaluation(t, s)
	tin := r7aAssertLaterEvaluation(t, newTestServer(t))
	r7aAssertUnauthenticatedAndEmptyActor(t, s, draft.Reference, tin)
}

func assertVATProofList(t *testing.T, outcome string, groups [][]string) {
	t.Helper()
	if outcome == "refused" {
		if groups == nil || len(groups) != 0 {
			t.Fatal(groups)
		}
		return
	}
	if len(groups) != 1 || len(groups[0]) != 1 || groups[0][0] != turnoverProof {
		t.Fatal(groups)
	}
}
