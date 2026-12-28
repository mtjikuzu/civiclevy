package e2e

import (
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

// journeyDecision is the registration decision record exposed to screens.
type journeyDecision struct {
	Target   string `json:"target"`
	Revision int    `json:"revision"`
	Action   string `json:"action"`
	Actor    string `json:"actor"`
	Office   string `json:"office"`
	Reason   string `json:"reason"`
}

type journeyGuidance struct {
	NextStep string   `json:"next_step"`
	Channels []string `json:"channels"`
}

type journeyFieldScore struct {
	Highlight        string `json:"highlight"`
	Field            string `json:"field"`
	ApplicationValue string `json:"application_value"`
	CandidateValue   string `json:"candidate_value"`
	Score            int    `json:"score"`
}

type journeyComparisonField struct {
	Field            string `json:"field"`
	ApplicationValue string `json:"application_value"`
	CandidateValue   string `json:"candidate_value"`
	Highlight        string `json:"highlight"`
}

type journeyCandidate struct {
	Application          string                   `json:"application"`
	Revision             int                      `json:"revision"`
	CandidateReference   string                   `json:"candidate_reference"`
	CandidateKind        string                   `json:"candidate_kind"`
	CandidateApplication string                   `json:"candidate_application"`
	Criterion            string                   `json:"criterion"`
	Reason               string                   `json:"reason"`
	Corroboration        []string                 `json:"corroboration"`
	Score                int                      `json:"score"`
	MatchBand            string                   `json:"match_band"`
	FieldScores          []journeyFieldScore      `json:"field_scores"`
	Comparison           []journeyComparisonField `json:"comparison"`
	RegistrationStatus   string                   `json:"registration_status"`
	TaxpayerReference    string                   `json:"taxpayer_reference"`
	NextStep             string                   `json:"next_step"`
	Office               string                   `json:"office"`
	Resolution           string                   `json:"resolution"`
	Reviewer             string                   `json:"reviewer"`
	ResolutionSignature  string                   `json:"resolution_signature"`
	ResolutionReason     string                   `json:"resolution_reason"`
	ResolvedAt           *string                  `json:"resolved_at"`
	PackVersion          string                   `json:"pack_version"`
}

type journeyApplication struct {
	Reference         string             `json:"reference"`
	Kind              string             `json:"kind"`
	Purpose           string             `json:"purpose"`
	State             string             `json:"state"`
	Revision          int                `json:"revision"`
	Owner             string             `json:"owner"`
	Office            string             `json:"office"`
	Holds             []string           `json:"holds"`
	Party             string             `json:"party"`
	Taxpayer          *taxpayerSummary   `json:"taxpayer"`
	Decisions         []journeyDecision  `json:"decisions"`
	Candidates        []journeyCandidate `json:"candidates"`
	Guidance          *journeyGuidance   `json:"guidance"`
	TypeRegistrations []typeRegistration `json:"type_registrations"`
}

func journeyRequest(t *testing.T, a *app, token, method, path string, body any) httpResult {
	t.Helper()
	var raw string
	if body != nil {
		var err error
		raw, err = encodeBody(body)
		if err != nil {
			t.Fatalf("encode %s %s: %v", method, path, err)
		}
	}
	resp, err := a.do(t.Context(), method, path, token, raw, "")
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	return resp
}

func journeyExpectStatus(t *testing.T, step string, resp httpResult, want int) {
	t.Helper()
	if err := expectStatus(step, resp, want); err != nil {
		t.Fatal(err)
	}
}

func journeyExpectForbidden(t *testing.T, step string, resp httpResult) {
	t.Helper()
	if err := checkProblem(step, resp, http.StatusForbidden); err != nil {
		t.Fatal(err)
	}
	var problem api.Problem
	if err := json.Unmarshal(resp.Body, &problem); err != nil {
		t.Fatalf("%s: decode problem: %v", step, err)
	}
	if problem.Detail == "" {
		t.Fatalf("%s: problem has no detail: %+v", step, problem)
	}
}

func journeyExpectFieldProblem(t *testing.T, step string, resp httpResult, pointer, reason string) {
	t.Helper()
	if err := checkProblem(step, resp, http.StatusUnprocessableEntity); err != nil {
		t.Fatal(err)
	}
	var problem api.Problem
	if err := json.Unmarshal(resp.Body, &problem); err != nil {
		t.Fatalf("%s: decode problem: %v", step, err)
	}
	for _, issue := range problem.Errors {
		if issue.Pointer == pointer && issue.Reason == reason && issue.Detail != "" {
			return
		}
	}
	t.Fatalf("%s: problem errors = %+v, want %s/%s with detail", step, problem.Errors, pointer, reason)
}

func journeyCreateDraft(t *testing.T, a *app, token, kind string, profile map[string]any) draftResponse {
	t.Helper()
	body, err := draftBody(kind, "full", profile)
	if err != nil {
		t.Fatalf("encode draft: %v", err)
	}
	resp := journeyRequest(t, a, token, http.MethodPost, "/api/v1/parties/drafts", json.RawMessage(body))
	journeyExpectStatus(t, "create draft", resp, http.StatusCreated)
	var draft draftResponse
	journeyDecode(t, "create draft", resp, &draft)
	if draft.Reference == "" || draft.State != "draft" || draft.Revision != 1 {
		t.Fatalf("created draft = %+v", draft)
	}
	return draft
}

func journeySubmit(t *testing.T, a *app, token, reference string) journeyApplication {
	t.Helper()
	resp := journeyRequest(t, a, token, http.MethodPost,
		"/api/v1/registrations/"+reference+"/submit", map[string]any{"revision": 1})
	journeyExpectStatus(t, "submit "+reference, resp, http.StatusOK)
	var app journeyApplication
	journeyDecode(t, "submit "+reference, resp, &app)
	if app.Reference != reference || app.Revision != 1 {
		t.Fatalf("submitted application = %+v", app)
	}
	return app
}

func journeyApprove(t *testing.T, a *app, token, reference string) journeyApplication {
	t.Helper()
	resp := journeyRequest(t, a, token, http.MethodPost,
		"/api/v1/registrations/"+reference+"/approve", map[string]any{"revision": 1})
	journeyExpectStatus(t, "approve "+reference, resp, http.StatusOK)
	var app journeyApplication
	journeyDecode(t, "approve "+reference, resp, &app)
	if app.State != "completed" || app.Taxpayer == nil || app.Taxpayer.TIN == "" ||
		app.Taxpayer.Status != "active" || app.Party == "" {
		t.Fatalf("approved application = %+v", app)
	}
	return app
}

func journeyApprovedTaxpayer(t *testing.T, a *app, token, kind string, profile map[string]any) journeyApplication {
	t.Helper()
	draft := journeyCreateDraft(t, a, token, kind, profile)
	submitted := journeySubmit(t, a, token, draft.Reference)
	if submitted.State != "submitted" {
		t.Fatalf("setup submission %s = %+v", draft.Reference, submitted)
	}
	return journeyApprove(t, a, testTokenCheckerA, draft.Reference)
}

func journeyIndividual(document, given, family, email, phone, bank string) map[string]any {
	profile := validIndividualProfile()
	profile["given_names"] = given
	profile["family_name"] = family
	profile["identity"] = map[string]any{
		"document_kind":   "card",
		"issuing_country": "HOME",
		"document_number": document,
	}
	profile["contact"] = map[string]any{"email": email, "phone": phone}
	profile["bank_reference"] = bank
	return profile
}

func journeyString(t *testing.T, a *app, query string, args ...any) string {
	t.Helper()
	var out string
	if err := a.store.QueryRow(t.Context(), query, args...).Scan(&out); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return out
}

func journeyRecords(t *testing.T, a *app) string {
	t.Helper()
	return journeyString(t, a, `SELECT 'taxpayers=' || (SELECT count(*) FROM taxpayer)
 || ' parties=' || (SELECT count(*) FROM party)
 || ' active_identities=' || (SELECT count(*) FROM identity_record WHERE state='active')
 || ' types=' || (SELECT count(*) FROM type_registration)`)
}

func journeyFindDecision(decisions []journeyDecision, action string) (journeyDecision, bool) {
	for _, decision := range decisions {
		if decision.Action == action {
			return decision, true
		}
	}
	return journeyDecision{}, false
}

func journeyFindCandidate(t *testing.T, candidates []journeyCandidate, criterion string) journeyCandidate {
	t.Helper()
	for _, candidate := range candidates {
		if candidate.Criterion == criterion {
			return candidate
		}
	}
	t.Fatalf("candidate %q not found in %+v", criterion, candidates)
	return journeyCandidate{}
}

func journeyVerifyDisposition(t *testing.T, pack *countrypack.Pack, application string, candidate journeyCandidate) {
	t.Helper()
	if candidate.ResolutionSignature == "" || candidate.ResolvedAt == nil {
		t.Fatalf("candidate %+v has no signed disposition", candidate)
	}
	resolvedAt, err := time.Parse(time.RFC3339Nano, *candidate.ResolvedAt)
	if err != nil {
		t.Fatalf("parse resolved_at %q: %v", *candidate.ResolvedAt, err)
	}
	payload, err := json.Marshal([]any{
		"civiclevy/duplicate/v1", application, candidate.Revision, candidate.CandidateReference,
		candidate.Criterion, candidate.Office, candidate.PackVersion, candidate.Resolution,
		candidate.Reviewer, candidate.ResolutionReason, resolvedAt.UnixMicro(),
	})
	if err != nil {
		t.Fatalf("encode disposition: %v", err)
	}
	publicKey, err := hex.DecodeString(pack.Credential.PublicKey)
	if err != nil || len(publicKey) != ed25519.PublicKeySize {
		t.Fatalf("pack public key is invalid: %v", err)
	}
	signature, err := hex.DecodeString(candidate.ResolutionSignature)
	if err != nil {
		t.Fatalf("decode disposition signature: %v", err)
	}
	if !ed25519.Verify(publicKey, payload, signature) {
		t.Fatalf("candidate %s disposition signature does not verify", candidate.CandidateReference)
	}
}

func journeyAssertNotContains(t *testing.T, step, body string, hidden ...string) {
	t.Helper()
	for _, value := range hidden {
		if strings.Contains(body, value) {
			t.Fatalf("%s disclosed %q: %s", step, value, body)
		}
	}
}

type j15State struct {
	Application string
	Reservation string
	Decisions   string
	Rejected    string
	Notice      string
	Records     string
	Apps        string
}

type j15Fixture struct {
	a           *app
	applicant   string
	reference   string
	replacement string
	reason      string
}

func (f *j15Fixture) snapshot(t *testing.T) j15State {
	t.Helper()
	return j15State{
		Application: journeyString(t, f.a,
			`SELECT office || ':' || state || '@' || revision || ':[' || COALESCE(array_to_string(holds, ','), '') || ']'
			 FROM party_application WHERE reference = $1`, f.reference),
		Reservation: journeyString(t, f.a,
			`SELECT COALESCE(string_agg(state, ',' ORDER BY reference), '')
			 FROM identity_record WHERE application = $1`, f.reference),
		Decisions: journeyString(t, f.a,
			`SELECT COALESCE(string_agg(action || ':' || COALESCE(reason, '') || ':' || actor, ',' ORDER BY id), '')
			 FROM registration_decision WHERE target = $1`, f.reference),
		Rejected: journeyString(t, f.a,
			`SELECT count(*)::text FROM history_record
			 WHERE target = $1 AND action = 'application_rejected' AND actor = 'principal-checker-a'
			   AND reason = $2 AND previous_state = 'submitted' AND next_state = 'rejected'`, f.reference, f.reason),
		Notice: journeyString(t, f.a,
			`SELECT COALESCE(string_agg(event_type || ':' || COALESCE(data->>'next_state', '') || ':' || COALESCE(data->>'reason', ''), ',' ORDER BY sequence), '')
			 FROM domain_events_outbox
			 WHERE subject = $1 AND data->>'action' = 'application_rejected'`, f.reference),
		Records: journeyRecords(t, f.a),
		Apps: journeyString(t, f.a,
			`SELECT COALESCE(string_agg(state || ':' || total, ',' ORDER BY state), '')
			 FROM (SELECT state, count(*)::text AS total FROM party_application
			       WHERE owner = 'principal-applicant-1' AND purpose = 'full' GROUP BY state) grouped`),
	}
}

func (f *j15Fixture) openAndSubmit(t *testing.T) {
	t.Helper()
	draft := journeyCreateDraft(t, f.a, f.applicant, "individual", validIndividualProfile())
	f.reference = draft.Reference
	if draft.Owner != "principal-"+f.applicant {
		t.Fatalf("draft owner = %q", draft.Owner)
	}
	app := journeySubmit(t, f.a, f.applicant, f.reference)
	if app.State != "submitted" || len(app.Holds) != 0 || app.Taxpayer != nil {
		t.Fatalf("submitted application = %+v", app)
	}
}

func (f *j15Fixture) refuseRejections(t *testing.T) {
	t.Helper()
	path := "/api/v1/registrations/" + f.reference + "/reject"
	resp := journeyRequest(t, f.a, f.applicant, http.MethodPost, path,
		map[string]any{"revision": 1, "reason": "applicant cannot decide"})
	journeyExpectForbidden(t, "applicant reject", resp)

	resp = journeyRequest(t, f.a, testTokenCheckerA, http.MethodPost, path, map[string]any{"revision": 1})
	journeyExpectFieldProblem(t, "reject without reason", resp, "/reason", "missing")

	resp = journeyRequest(t, f.a, testTokenCheckerA, http.MethodPost, path,
		map[string]any{"revision": 1, "reason": "   "})
	journeyExpectFieldProblem(t, "reject with blank reason", resp, "/reason", "blank")

	resp = journeyRequest(t, f.a, testTokenCheckerA, http.MethodPost, path,
		map[string]any{"revision": 1, "reason": strings.Repeat("a", 501)})
	journeyExpectFieldProblem(t, "reject with overlong reason", resp, "/reason", "too_long")

	resp = journeyRequest(t, f.a, testTokenCheckerA, http.MethodPost, path,
		map[string]any{"revision": 2, "reason": "stale decision"})
	journeyConflict(t, "reject with stale revision", resp, "/revision", "stale_revision")
}

func (f *j15Fixture) rejectWithReason(t *testing.T) {
	t.Helper()
	resp := journeyRequest(t, f.a, testTokenCheckerA, http.MethodPost,
		"/api/v1/registrations/"+f.reference+"/reject", map[string]any{"revision": 1, "reason": f.reason})
	journeyExpectStatus(t, "reject application", resp, http.StatusOK)
	var app journeyApplication
	journeyDecode(t, "reject application", resp, &app)
	if app.State != "rejected" || app.Revision != 1 || app.Taxpayer != nil || len(app.TypeRegistrations) != 0 {
		t.Fatalf("rejected application = %+v", app)
	}
	decision, found := journeyFindDecision(app.Decisions, "rejected")
	if !found || decision.Reason != f.reason || decision.Actor != "principal-checker-a" ||
		decision.Office != "A" || decision.Revision != 1 {
		t.Fatalf("rejected decision = %+v in %+v", decision, app.Decisions)
	}
}

func (f *j15Fixture) readRejected(t *testing.T) {
	t.Helper()
	resp := journeyRequest(t, f.a, f.applicant, http.MethodGet, "/api/v1/registrations/"+f.reference, nil)
	journeyExpectStatus(t, "read rejected application", resp, http.StatusOK)
	var app journeyApplication
	journeyDecode(t, "read rejected application", resp, &app)
	if app.State != "rejected" || app.Taxpayer != nil || app.Guidance == nil ||
		!strings.Contains(app.Guidance.NextStep, "rejection reason") {
		t.Fatalf("applicant rejected view = %+v", app)
	}
	decision, found := journeyFindDecision(app.Decisions, "rejected")
	if !found || decision.Reason != f.reason {
		t.Fatalf("rejected reason missing from applicant view: %+v", app.Decisions)
	}
}

func (f *j15Fixture) openNewApplication(t *testing.T) {
	t.Helper()
	draft := journeyCreateDraft(t, f.a, f.applicant, "individual", validIndividualProfile())
	if draft.Reference == f.reference {
		t.Fatalf("new draft reused rejected reference %s", f.reference)
	}
	f.replacement = draft.Reference
}

func (f *j15Fixture) refusedReopen(t *testing.T) {
	t.Helper()
	resp := journeyRequest(t, f.a, f.applicant, http.MethodPost,
		"/api/v1/registrations/"+f.reference+"/revise", map[string]any{
			"revision": 1, "reason": "reopen rejected", "profile": validIndividualProfile(),
		})
	journeyConflict(t, "reopen rejected application beside new draft", resp, "/application", "application_already_open")
	open := journeyRequest(t, f.a, f.applicant, http.MethodGet,
		"/api/v1/registrations/"+f.replacement, nil)
	journeyExpectStatus(t, "new draft remains open", open, http.StatusOK)
	var app journeyApplication
	journeyDecode(t, "new draft remains open", open, &app)
	if app.State != "draft" || app.Reference != f.replacement {
		t.Fatalf("replacement draft after refused reopen = %+v", app)
	}
}

// TestJ15RejectionJourneyThroughHTTP follows the unhappy ending from a submitted
// individual application through rejected attempts, a recorded rejection with
// its queued decision notice and no taxpayer, a new application for the same
// owner, and the refused attempt to reopen the rejected one beside it.
func TestJ15RejectionJourneyThroughHTTP(t *testing.T) {
	t.Parallel()
	db := newTestDatabase(t, "j15rejection")
	f := &j15Fixture{
		a:         startApp(t, db.url),
		applicant: testTokenApplicant1,
		reason:    "identity document number needs correction",
	}

	submitted := j15State{
		Application: "A:submitted@1:[]",
		Reservation: "pending",
		Decisions:   "submitted::principal-applicant-1",
		Rejected:    "0",
		Notice:      "",
		Records:     "taxpayers=0 parties=0 active_identities=0 types=0",
		Apps:        "submitted:1",
	}
	rejected := j15State{
		Application: "A:rejected@1:[]",
		Reservation: "rejected",
		Decisions:   "submitted::principal-applicant-1,rejected:" + f.reason + ":principal-checker-a",
		Rejected:    "1",
		Notice:      "io.civiclevy.registry.application_rejected:rejected:" + f.reason,
		Records:     "taxpayers=0 parties=0 active_identities=0 types=0",
		Apps:        "rejected:1",
	}
	besideNewDraft := rejected
	besideNewDraft.Apps = "draft:1,rejected:1"

	steps := []struct {
		name string
		act  func(*testing.T)
		want j15State
	}{
		{"the applicant opens and submits an individual application", f.openAndSubmit, submitted},
		{"refused rejections name their field or rule and leave the application submitted", f.refuseRejections, submitted},
		{"the checker rejects with a recorded reason and no taxpayer or tax type is created", f.rejectWithReason, rejected},
		{"the applicant reads the rejection reason and next step", f.readRejected, rejected},
		{"the applicant opens a new application", f.openNewApplication, besideNewDraft},
		{"the rejected application cannot reopen beside the new draft", f.refusedReopen, besideNewDraft},
	}
	for _, step := range steps {
		t.Logf("%s", step.name)
		step.act(t)
		if got := f.snapshot(t); got != step.want {
			t.Fatalf("%s: state = %+v, want %+v", step.name, got, step.want)
		}
	}
}

type j17State struct {
	Application string
	Reservation string
	Candidates  string
	Decisions   string
	Records     string
}

type j17Fixture struct {
	a             *app
	pack          *countrypack.Pack
	individual    journeyApplication
	organisation  journeyApplication
	applicant     string
	targetProfile map[string]any
	target        string
	nameCandidate string
	resolveReason string
}

func (f *j17Fixture) snapshot(t *testing.T) j17State {
	t.Helper()
	return j17State{
		Application: journeyString(t, f.a,
			`SELECT office || ':' || state || '@' || revision || ':[' || COALESCE(array_to_string(holds, ','), '') || ']'
			 FROM party_application WHERE reference = $1`, f.target),
		Reservation: journeyString(t, f.a,
			`SELECT COALESCE(string_agg(state, ',' ORDER BY reference), '')
			 FROM identity_record WHERE application = $1`, f.target),
		Candidates: journeyString(t, f.a,
			`SELECT COALESCE(string_agg(criterion || ':' || match_band || ':' || score || ':' || resolution
			   || ':' || COALESCE(reviewer, '') || ':' || COALESCE(resolution_reason, ''), ',' ORDER BY criterion), '')
			 FROM review_candidate WHERE application = $1 AND revision = 1`, f.target),
		Decisions: journeyString(t, f.a,
			`SELECT COALESCE(string_agg(action || ':' || COALESCE(reason, '') || ':' || actor, ',' ORDER BY id), '')
			 FROM registration_decision WHERE target = $1`, f.target),
		Records: journeyRecords(t, f.a),
	}
}

func (f *j17Fixture) submitHeld(t *testing.T) {
	t.Helper()
	draft := journeyCreateDraft(t, f.a, f.applicant, "individual", f.targetProfile)
	f.target = draft.Reference
	if draft.Owner != "principal-"+f.applicant {
		t.Fatalf("draft owner = %q", draft.Owner)
	}
	resp := journeyRequest(t, f.a, f.applicant, http.MethodPost,
		"/api/v1/registrations/"+f.target+"/submit", map[string]any{"revision": 1})
	journeyExpectStatus(t, "submit held application", resp, http.StatusOK)
	var app journeyApplication
	journeyDecode(t, "submit held application", resp, &app)
	if app.State != "held" || app.Revision != 1 || app.Taxpayer != nil ||
		len(app.Holds) != 1 || app.Holds[0] != "possible_match" || len(app.Candidates) != 0 {
		t.Fatalf("held application response = %+v", app)
	}
	body := string(resp.Body)
	if strings.Contains(body, `"candidates"`) {
		t.Fatalf("held response disclosed candidates: %s", body)
	}
	journeyAssertNotContains(t, "held response", body,
		f.individual.Reference, f.organisation.Reference,
		f.individual.Party, f.organisation.Party,
		f.individual.Taxpayer.TIN, f.organisation.Taxpayer.TIN,
		"Example Holdings Ltd")
}

func (f *j17Fixture) readGenericHold(t *testing.T) {
	t.Helper()
	resp := journeyRequest(t, f.a, f.applicant, http.MethodGet, "/api/v1/registrations/"+f.target, nil)
	journeyExpectStatus(t, "read held application", resp, http.StatusOK)
	var app journeyApplication
	journeyDecode(t, "read held application", resp, &app)
	if app.State != "held" || len(app.Holds) != 1 || app.Holds[0] != "possible_match" ||
		len(app.Candidates) != 0 || app.Taxpayer != nil {
		t.Fatalf("applicant held view = %+v", app)
	}
	journeyAssertNotContains(t, "applicant held view", string(resp.Body),
		f.individual.Reference, f.organisation.Reference,
		f.individual.Party, f.organisation.Party,
		f.individual.Taxpayer.TIN, f.organisation.Taxpayer.TIN)
	queue := journeyRequest(t, f.a, f.applicant, http.MethodGet, "/api/v1/registrations/controller-queue", nil)
	journeyExpectForbidden(t, "applicant controller queue", queue)
}

func (f *j17Fixture) assertControllerName(t *testing.T, app journeyApplication) {
	t.Helper()
	name := journeyFindCandidate(t, app.Candidates, "name_equal")
	f.nameCandidate = name.CandidateReference
	if name.CandidateApplication != f.individual.Reference || name.MatchBand != "blocking" ||
		name.Score != 100 || name.Resolution != "open" || name.RegistrationStatus != "active" ||
		name.TaxpayerReference != f.individual.Taxpayer.Reference ||
		name.NextStep != "Check whether the applicant is already registered." ||
		len(name.FieldScores) != 1 || name.FieldScores[0].Field != "official_name:official_name" ||
		name.FieldScores[0].ApplicationValue != "ada l." ||
		name.FieldScores[0].CandidateValue != "ada l." ||
		name.FieldScores[0].Score != 100 || name.FieldScores[0].Highlight != "equal" {
		t.Fatalf("name comparison = %+v", name)
	}
	comparedOfficialName := false
	comparedIssuer := false
	for _, field := range name.Comparison {
		if field.Field == "official_name" && field.ApplicationValue == "Ada L." &&
			field.CandidateValue == "Ada L." && field.Highlight == "equal" {
			comparedOfficialName = true
		}
		if field.Field == "issuer" && field.ApplicationValue == "AWAY" &&
			field.CandidateValue == "HOME" && field.Highlight == "different" {
			comparedIssuer = true
		}
	}
	if !comparedOfficialName || !comparedIssuer {
		t.Fatalf("controller comparison lacks side-by-side fields: %+v", name.Comparison)
	}
}

func (f *j17Fixture) controllerComparison(t *testing.T) {
	t.Helper()
	resp := journeyRequest(t, f.a, testTokenCheckerA, http.MethodGet, "/api/v1/registrations/"+f.target, nil)
	journeyExpectStatus(t, "controller comparison", resp, http.StatusOK)
	var app journeyApplication
	journeyDecode(t, "controller comparison", resp, &app)
	if app.State != "held" || len(app.Candidates) != 2 {
		t.Fatalf("controller comparison = %+v", app)
	}
	f.assertControllerName(t, app)
	email := journeyFindCandidate(t, app.Candidates, "email_equal")
	if email.CandidateApplication != f.organisation.Reference || email.MatchBand != "advisory" ||
		email.Resolution != "open" || email.RegistrationStatus != "active" ||
		email.TaxpayerReference != f.organisation.Taxpayer.Reference {
		t.Fatalf("email comparison = %+v", email)
	}
	queueResp := journeyRequest(t, f.a, testTokenCheckerA, http.MethodGet,
		"/api/v1/registrations/controller-queue", nil)
	journeyExpectStatus(t, "controller queue", queueResp, http.StatusOK)
	var queue []journeyApplication
	journeyDecode(t, "controller queue", queueResp, &queue)
	if len(queue) != 1 || queue[0].Reference != f.target || len(queue[0].Candidates) != 2 {
		t.Fatalf("controller queue = %+v", queue)
	}
}

func (f *j17Fixture) refuseHeldApproval(t *testing.T) {
	t.Helper()
	resp := journeyRequest(t, f.a, testTokenCheckerA, http.MethodPost,
		"/api/v1/registrations/"+f.target+"/approve", map[string]any{"revision": 1})
	journeyConflict(t, "approve held application", resp, "/holds", "duplicate_hold")
}

func (f *j17Fixture) refuseResolutions(t *testing.T) {
	t.Helper()
	path := "/api/v1/registrations/" + f.target + "/candidates/" + f.nameCandidate + "/resolve"

	resp := journeyRequest(t, f.a, f.applicant, http.MethodPost, path,
		map[string]any{"revision": 1, "resolution": "distinct", "reason": "applicant decides"})
	journeyExpectForbidden(t, "applicant resolution", resp)

	resp = journeyRequest(t, f.a, testTokenMakerB, http.MethodPost, path,
		map[string]any{"revision": 1, "resolution": "distinct", "reason": "maker cannot decide"})
	journeyExpectForbidden(t, "maker resolution", resp)

	resp = journeyRequest(t, f.a, testTokenCheckerA2, http.MethodPost, path,
		map[string]any{"revision": 1, "reason": "missing resolution"})
	journeyExpectFieldProblem(t, "resolution missing value", resp, "/resolution", "missing")

	resp = journeyRequest(t, f.a, testTokenCheckerA2, http.MethodPost, path,
		map[string]any{"revision": 1, "resolution": "maybe", "reason": "unknown resolution"})
	journeyExpectFieldProblem(t, "resolution unknown value", resp, "/resolution", "unknown_code")

	resp = journeyRequest(t, f.a, testTokenCheckerA2, http.MethodPost, path,
		map[string]any{"revision": 1, "resolution": "distinct"})
	journeyExpectFieldProblem(t, "resolution missing reason", resp, "/reason", "missing")

	resp = journeyRequest(t, f.a, testTokenCheckerA2, http.MethodPost, path,
		map[string]any{"revision": 1, "resolution": "distinct", "reason": "   "})
	journeyExpectFieldProblem(t, "resolution blank reason", resp, "/reason", "blank")

	resp = journeyRequest(t, f.a, testTokenCheckerA2, http.MethodPost, path,
		map[string]any{"revision": 2, "resolution": "distinct", "reason": "stale"})
	journeyConflict(t, "resolution stale revision", resp, "/revision", "stale_revision")
}

func (f *j17Fixture) resolveNameDistinct(t *testing.T) {
	t.Helper()
	resp := journeyRequest(t, f.a, testTokenCheckerA2, http.MethodPost,
		"/api/v1/registrations/"+f.target+"/candidates/"+f.nameCandidate+"/resolve",
		map[string]any{"revision": 1, "resolution": "distinct", "reason": f.resolveReason})
	journeyExpectStatus(t, "resolve name comparison", resp, http.StatusOK)
	var app journeyApplication
	journeyDecode(t, "resolve name comparison", resp, &app)
	if app.State != "submitted" || len(app.Holds) != 0 || len(app.Candidates) != 2 {
		t.Fatalf("released application = %+v", app)
	}
	name := journeyFindCandidate(t, app.Candidates, "name_equal")
	if name.Resolution != "distinct" || name.Reviewer != "principal-checker-a2" ||
		name.ResolutionReason != f.resolveReason || name.ResolutionSignature == "" || name.ResolvedAt == nil {
		t.Fatalf("signed name comparison = %+v", name)
	}
	journeyVerifyDisposition(t, f.pack, f.target, name)
	email := journeyFindCandidate(t, app.Candidates, "email_equal")
	if email.Resolution != "open" || email.MatchBand != "advisory" {
		t.Fatalf("advisory email comparison = %+v", email)
	}
}

func (f *j17Fixture) approveCleared(t *testing.T) {
	t.Helper()
	app := journeyApprove(t, f.a, testTokenCheckerA, f.target)
	if app.Party == f.individual.Party || app.Party == f.organisation.Party {
		t.Fatalf("approved application reused an existing party: %+v", app)
	}
	if app.Taxpayer.TIN == f.individual.Taxpayer.TIN ||
		app.Taxpayer.TIN == f.organisation.Taxpayer.TIN {
		t.Fatalf("approved application reused an existing TIN: %+v", app.Taxpayer)
	}
	decision, found := journeyFindDecision(app.Decisions, "approved")
	if !found || decision.Actor != "principal-checker-a" || decision.Revision != 1 {
		t.Fatalf("approval decision = %+v in %+v", decision, app.Decisions)
	}
	read := journeyRequest(t, f.a, testTokenCheckerA, http.MethodGet, "/api/v1/registrations/"+f.target, nil)
	journeyExpectStatus(t, "read completed application", read, http.StatusOK)
	var completedApp journeyApplication
	journeyDecode(t, "read completed application", read, &completedApp)
	if completedApp.State != "completed" || completedApp.Taxpayer == nil ||
		completedApp.Taxpayer.TIN != app.Taxpayer.TIN {
		t.Fatalf("completed application read = %+v", completedApp)
	}
}

// TestJ17DuplicateResolutionJourneyThroughHTTP follows a held application whose
// name matches an active individual and whose shared email matches an active
// organisation. The applicant sees only the generic hold; the serving office
// controller sees both records side by side, including the advisory contact
// comparison; an independent officer signs the blocking name comparison
// distinct; the advisory email stays on record without blocking; and the
// application completes with its own TIN.
func TestJ17DuplicateResolutionJourneyThroughHTTP(t *testing.T) {
	t.Parallel()
	db := newTestDatabase(t, "j17duplicate")
	a := startApp(t, db.url)
	pack, err := testpack.Default(clock.NewFixedClock(testInstant))
	if err != nil {
		t.Fatalf("load country pack: %v", err)
	}
	individual := journeyApprovedTaxpayer(t, a, testTokenApplicant1, "individual",
		journeyIndividual("000000001", "Ada", "Lovelace", "ada@example.test", "+12345678", "BANKREF12345"))
	organisationProfile := validOrganisationProfile()
	organisationProfile["contact"] = map[string]any{"email": "office@example.test", "phone": "+19876543"}
	organisation := journeyApprovedTaxpayer(t, a, testTokenApplicant1, "organisation", organisationProfile)
	if organisation.Taxpayer.TIN == individual.Taxpayer.TIN ||
		organisation.Taxpayer.Reference == individual.Taxpayer.Reference {
		t.Fatalf("setup taxpayers share identity: %+v / %+v", individual.Taxpayer, organisation.Taxpayer)
	}
	targetProfile := validIndividualProfile()
	targetProfile["identity"] = map[string]any{
		"document_kind":   "passport",
		"issuing_country": "AWAY",
		"document_number": "AB123456",
		"document_expiry": "2028-01-01",
	}
	targetProfile["contact"] = map[string]any{"email": "office@example.test", "phone": "+12345679"}
	targetProfile["bank_reference"] = "BANKU0000012"
	f := &j17Fixture{
		a: a, pack: pack, individual: individual, organisation: organisation,
		applicant: testTokenApplicant2, targetProfile: targetProfile,
		resolveReason: "Different identity documents and birth records",
	}

	held := j17State{
		Application: "A:held@1:[possible_match]",
		Reservation: "pending",
		Candidates:  "email_equal:advisory:0:open::,name_equal:blocking:100:open::",
		Decisions:   "submitted::principal-applicant-2,held:possible_match:principal-applicant-2",
		Records:     "taxpayers=2 parties=2 active_identities=2 types=0",
	}
	cleared := held
	cleared.Application = "A:submitted@1:[]"
	cleared.Candidates = "email_equal:advisory:0:open::,name_equal:blocking:100:distinct:principal-checker-a2:" + f.resolveReason
	cleared.Decisions = "submitted::principal-applicant-2,held:possible_match:principal-applicant-2," +
		"submitted:all current causes cleared:principal-checker-a2"
	completed := cleared
	completed.Application = "A:completed@1:[]"
	completed.Reservation = "active"
	completed.Decisions += ",approved::principal-checker-a"
	completed.Records = "taxpayers=3 parties=3 active_identities=3 types=0"

	steps := []struct {
		name string
		act  func(*testing.T)
		want j17State
	}{
		{"the applicant submits and is held without seeing other records", f.submitHeld, held},
		{"the applicant reads only the generic hold and cannot open the controller queue", f.readGenericHold, held},
		{"the serving office controller sees both records side by side", f.controllerComparison, held},
		{"a held application cannot be approved before its blocking comparison is signed off", f.refuseHeldApproval, held},
		{"invalid or unauthorised resolutions name the field or rule and leave the comparison open", f.refuseResolutions, held},
		{"an independent officer signs the name comparison distinct and releases the application", f.resolveNameDistinct, cleared},
		{"the independent checker approves the cleared application and allocates its TIN", f.approveCleared, completed},
	}
	for _, step := range steps {
		t.Logf("%s", step.name)
		step.act(t)
		if got := f.snapshot(t); got != step.want {
			t.Fatalf("%s: state = %+v, want %+v", step.name, got, step.want)
		}
	}
}
