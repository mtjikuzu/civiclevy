package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/api"
)

const (
	taxTokenApplicant  = testTokenApplicant1
	taxTokenMaker      = testTokenMakerA
	taxTokenChecker    = testTokenCheckerA
	taxTokenSupervisor = "supervisor-a"
	taxToday           = "2026-12-15"
	taxFutureStart     = "2027-01-15"
)

var taxValidSelections = []map[string]any{
	{"type": "vat", "voluntary": true},
	{"type": "paye", "details": map[string]any{"permanent": 10, "temporary": 7, "total": 17, "pay_day": 31}},
	{"type": "customs_excise"},
}

type taxChoiceView struct {
	Type              string                  `json:"type"`
	RequestedStart    string                  `json:"requested_start"`
	Voluntary         bool                    `json:"voluntary"`
	Details           *taxRegistrationDetails `json:"details"`
	RequiredEvidence  [][]string              `json:"required_evidence"`
	Outcome           string                  `json:"outcome"`
	RuleID            string                  `json:"rule_id"`
	Reasons           []string                `json:"reasons"`
	VoluntaryRequired bool                    `json:"voluntary_required"`
}

type taxEvaluationView struct {
	PackVersion string          `json:"pack_version"`
	Context     string          `json:"context"`
	Eligibility []taxChoiceView `json:"eligibility"`
}

type taxDecisionView struct {
	Action string `json:"action"`
	Actor  string `json:"actor"`
	Reason string `json:"reason"`
}

type taxHistoryView struct {
	Action string `json:"action"`
}

type taxStatusRequestView struct {
	Reference      string `json:"reference"`
	Registration   string `json:"registration"`
	PreviousState  string `json:"previous_state"`
	ProposedState  string `json:"proposed_state"`
	Reason         string `json:"reason"`
	Maker          string `json:"maker"`
	DecisionState  string `json:"decision_state"`
	DecidedBy      string `json:"decided_by"`
	DecisionReason string `json:"decision_reason"`
	TargetRevision int    `json:"target_revision"`
}

type taxTypeView struct {
	Reference         string                  `json:"reference"`
	Taxpayer          string                  `json:"taxpayer"`
	Type              string                  `json:"type"`
	State             string                  `json:"state"`
	RequestedStart    string                  `json:"requested_start"`
	Requester         string                  `json:"requester"`
	Voluntary         bool                    `json:"voluntary"`
	Provisional       bool                    `json:"provisional"`
	SourceApplication string                  `json:"source_application"`
	EffectiveStart    string                  `json:"effective_start"`
	Frequency         string                  `json:"frequency"`
	FirstPeriodStart  string                  `json:"first_period_start"`
	Revision          int                     `json:"revision"`
	Details           *taxRegistrationDetails `json:"details"`
	Decisions         []taxDecisionView       `json:"decisions"`
	History           []taxHistoryView        `json:"history"`
	StatusRequests    []taxStatusRequestView  `json:"status_requests"`
}

type taxRegistrationDetails struct {
	Total     *int `json:"total"`
	Permanent *int `json:"permanent"`
	Temporary *int `json:"temporary"`
	PayDay    *int `json:"pay_day"`
}

type taxBatchView struct {
	Taxpayer      string        `json:"taxpayer"`
	TIN           string        `json:"tin"`
	Registrations []taxTypeView `json:"registrations"`
}

type taxDraftView struct {
	Reference   string          `json:"reference"`
	State       string          `json:"state"`
	Revision    int             `json:"revision"`
	Owner       string          `json:"owner"`
	Maker       string          `json:"maker"`
	Source      string          `json:"source"`
	Selections  []taxChoiceView `json:"selections"`
	Eligibility []taxChoiceView `json:"eligibility"`
}

type taxApplicationView struct {
	Reference         string           `json:"reference"`
	State             string           `json:"state"`
	Revision          int              `json:"revision"`
	Party             string           `json:"party"`
	TaxpayerRef       string           `json:"taxpayer_reference"`
	Taxpayer          *taxpayerSummary `json:"taxpayer"`
	TypeRegistrations []taxTypeView    `json:"type_registrations"`
}

type taxAttachmentView struct {
	Reference   string `json:"reference"`
	Revision    int    `json:"revision"`
	Version     int    `json:"version"`
	ReviewState string `json:"review_state"`
	Verified    bool   `json:"verified"`
	SHA256      string `json:"sha256"`
}

type taxJourneyState struct {
	applications  int64
	taxpayers     int64
	application   string
	selections    int64
	evidence      string
	types         string
	decisions     int64
	typeHistory   int64
	reservations  int64
	statusRequest string
}

type taxJourney struct {
	t         *testing.T
	a         *app
	draft     string
	tin       string
	taxpayer  string
	futureRef string
	statusRef string
	profile   map[string]any
}

func (j *taxJourney) request(method, path, token, body string) httpResult {
	j.t.Helper()
	resp, err := j.a.do(j.t.Context(), method, path, token, body, "")
	if err != nil {
		j.t.Fatalf("%s %s: %v", method, path, err)
	}
	return resp
}

func (j *taxJourney) snapshot() taxJourneyState {
	j.t.Helper()
	return taxJourneyState{
		applications: taxScalarInt(j.t, j.a, `SELECT count(*) FROM party_application`),
		taxpayers:    taxScalarInt(j.t, j.a, `SELECT count(*) FROM taxpayer`),
		application:  taxScalarString(j.t, j.a, `SELECT COALESCE((SELECT state || '@' || revision FROM party_application WHERE reference = $1), '')`, j.draft),
		selections:   taxScalarInt(j.t, j.a, `SELECT COALESCE((SELECT jsonb_array_length(selections) FROM party_application WHERE reference = $1), 0)`, j.draft),
		evidence: taxScalarString(j.t, j.a, `SELECT COALESCE(string_agg(reference || '=' || review_state || ':' || scan, ',' ORDER BY reference), '')
			FROM application_evidence
			WHERE application = $1
			  AND revision = (SELECT revision FROM party_application WHERE reference = $1)
			  AND review_state <> 'superseded'`, j.draft),
		types: taxScalarString(j.t, j.a, `SELECT COALESCE(string_agg(type || '=' || state || ':' || COALESCE(to_char(effective_start, 'YYYY-MM-DD'), '') || ':' || voluntary::text || ':' || mandatory::text, ',' ORDER BY type, state, COALESCE(to_char(effective_start, 'YYYY-MM-DD'), ''), reference), '')
			FROM type_registration WHERE taxpayer = $1`, j.taxpayer),
		decisions:    taxScalarInt(j.t, j.a, `SELECT count(*) FROM type_registration_decision d JOIN type_registration r ON r.reference = d.target WHERE r.taxpayer = $1`, j.taxpayer),
		typeHistory:  taxScalarInt(j.t, j.a, `SELECT count(*) FROM history_record h JOIN type_registration r ON r.reference = h.target WHERE r.taxpayer = $1`, j.taxpayer),
		reservations: taxScalarInt(j.t, j.a, `SELECT count(*) FROM registration_reservation WHERE taxpayer = $1`, j.taxpayer),
		statusRequest: taxScalarString(j.t, j.a, `SELECT COALESCE(string_agg(r.type || ':' || s.previous_state || '>' || s.proposed_state || '=' || s.decision_state || ':' || s.maker || ':' || s.decided_by, ',' ORDER BY s.created_at, s.reference), '')
			FROM type_registration_status_request s JOIN type_registration r ON r.reference = s.registration WHERE r.taxpayer = $1`, j.taxpayer),
	}
}

func taxScalarString(t *testing.T, a *app, query string, args ...any) string {
	t.Helper()
	var value string
	if err := a.store.QueryRow(t.Context(), query, args...).Scan(&value); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return value
}

func taxScalarInt(t *testing.T, a *app, query string, args ...any) int64 {
	t.Helper()
	var value int64
	if err := a.store.QueryRow(t.Context(), query, args...).Scan(&value); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return value
}

func taxDecode[T any](t *testing.T, label string, resp httpResult, wantStatus int) T {
	t.Helper()
	if err := expectStatus(label, resp, wantStatus); err != nil {
		t.Fatal(err)
	}
	var out T
	if err := decodeBody(label, resp, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func taxProblem(t *testing.T, label string, resp httpResult, wantStatus int) api.Problem {
	t.Helper()
	if err := checkProblem(label, resp, wantStatus); err != nil {
		t.Fatal(err)
	}
	var problem api.Problem
	if err := decodeBody(label, resp, &problem); err != nil {
		t.Fatal(err)
	}
	return problem
}

func taxAssertField(t *testing.T, label string, resp httpResult, pointer, reason, detail string) {
	t.Helper()
	problem := taxProblem(t, label, resp, http.StatusUnprocessableEntity)
	for _, issue := range problem.Errors {
		if issue.Pointer == pointer && issue.Reason == reason && strings.Contains(issue.Detail, detail) {
			return
		}
	}
	t.Fatalf("%s: errors = %+v, want pointer %s reason %s detail containing %q", label, problem.Errors, pointer, reason, detail)
}

func taxAssertStatus(t *testing.T, label string, resp httpResult) {
	t.Helper()
	if err := checkProblem(label, resp, http.StatusForbidden); err != nil {
		t.Fatal(err)
	}
}

func taxAssertEqual[T comparable](t *testing.T, label string, got, want T) {
	t.Helper()
	if got != want {
		t.Fatalf("%s = %v, want %v", label, got, want)
	}
}

func taxAssertTrue(t *testing.T, label string, condition bool) {
	t.Helper()
	if !condition {
		t.Fatal(label)
	}
}

func taxFindChoice(t *testing.T, label string, choices []taxChoiceView, code string) taxChoiceView {
	t.Helper()
	for _, choice := range choices {
		if choice.Type == code {
			return choice
		}
	}
	t.Fatalf("%s: tax choice %s missing from %+v", label, code, choices)
	return taxChoiceView{}
}

func taxFindType(t *testing.T, label string, registrations []taxTypeView, code string) taxTypeView {
	t.Helper()
	for _, reg := range registrations {
		if reg.Type == code {
			return reg
		}
	}
	t.Fatalf("%s: tax type %s missing from %+v", label, code, registrations)
	return taxTypeView{}
}

func taxHistoryActions(reg taxTypeView) []string {
	actions := make([]string, 0, len(reg.History))
	for _, entry := range reg.History {
		actions = append(actions, entry.Action)
	}
	return actions
}

func taxChoicesBody(profile map[string]any, selections ...map[string]any) string {
	body := map[string]any{"kind": "organisation", "purpose": "full", "profile": profile}
	if selections != nil {
		items := make([]any, 0, len(selections))
		for _, selection := range selections {
			items = append(items, selection)
		}
		body["selections"] = items
	}
	data, _ := json.Marshal(body)
	return string(data)
}

func taxMustJSON(value any) string {
	data, err := json.Marshal(value)
	if err != nil {
		panic(fmt.Sprintf("encode journey body: %v", err))
	}
	return string(data)
}

func taxVoluntaryProfile() map[string]any {
	profile := validOrganisationProfile()
	profile["subtype"] = "private_company"
	profile["legal_form"] = "private_company"
	profile["annual_turnover"] = "100000.00"
	profile["employee_count"] = 3
	profile["import_intent"] = true
	profile["export_intent"] = false
	return profile
}

func taxAssertSnapshot(t *testing.T, label string, got, want taxJourneyState) {
	t.Helper()
	if got != want {
		t.Fatalf("%s durable state = %+v, want %+v", label, got, want)
	}
}

// TestTaxTypeOnboardingAndDecisionJourneyThroughHTTP follows J24 and J27 on the
// production wiring: a company asks which tax types it may take, elects
// voluntary VAT and captures its payroll headcount, proves its turnover before
// approval, receives mandatory active types beside pending requests, then has
// one request rejected, one withdrawn by the owner, and one future approval
// cancelled through an independent proposal and decision.
func TestTaxTypeOnboardingAndDecisionJourneyThroughHTTP(t *testing.T) {
	t.Parallel()
	j := &taxJourney{t: t, a: startApp(t, newTestDatabase(t, "taxtypes").url), profile: taxVoluntaryProfile()}

	empty := taxJourneyState{}
	draftOpen := taxJourneyState{applications: 1, application: "draft@1"}
	choicesChosen := taxJourneyState{applications: 1, application: "draft@2", selections: 3}
	proofUploaded := taxJourneyState{applications: 1, application: "draft@2", selections: 3, evidence: "TURNOVERPROOF=attached:clean"}
	submitted := taxJourneyState{applications: 1, application: "submitted@2", selections: 3, evidence: "TURNOVERPROOF=attached:clean"}
	proofVerified := taxJourneyState{applications: 1, application: "submitted@2", selections: 3, evidence: "TURNOVERPROOF=verified:clean"}
	approved := taxJourneyState{
		applications: 1, taxpayers: 1, application: "completed@2", selections: 3, evidence: "TURNOVERPROOF=verified:clean",
		types:     "customs_excise=pending::false:false,income_tax=active:" + taxToday + ":false:true,paye=active:" + taxToday + ":false:true,vat=pending::true:false",
		decisions: 2, typeHistory: 8,
	}
	vatRejected := taxJourneyState{
		applications: 1, taxpayers: 1, application: "completed@2", selections: 3, evidence: "TURNOVERPROOF=verified:clean",
		types:     "customs_excise=pending::false:false,income_tax=active:" + taxToday + ":false:true,paye=active:" + taxToday + ":false:true,vat=rejected::true:false",
		decisions: 3, typeHistory: 9,
	}
	customsWithdrawn := taxJourneyState{
		applications: 1, taxpayers: 1, application: "completed@2", selections: 3, evidence: "TURNOVERPROOF=verified:clean",
		types:     "customs_excise=cancelled::false:false,income_tax=active:" + taxToday + ":false:true,paye=active:" + taxToday + ":false:true,vat=rejected::true:false",
		decisions: 4, typeHistory: 10,
	}
	futureRequested := taxJourneyState{
		applications: 1, taxpayers: 1, application: "completed@2", selections: 3, evidence: "TURNOVERPROOF=verified:clean",
		types:     "customs_excise=cancelled::false:false,income_tax=active:" + taxToday + ":false:true,paye=active:" + taxToday + ":false:true,vat=pending::true:false,vat=rejected::true:false",
		decisions: 4, typeHistory: 11, reservations: 1,
	}
	futureApproved := taxJourneyState{
		applications: 1, taxpayers: 1, application: "completed@2", selections: 3, evidence: "TURNOVERPROOF=verified:clean",
		types:     "customs_excise=cancelled::false:false,income_tax=active:" + taxToday + ":false:true,paye=active:" + taxToday + ":false:true,vat=approved:" + taxFutureStart + ":true:false,vat=rejected::true:false",
		decisions: 5, typeHistory: 12,
	}
	cancelProposed := taxJourneyState{
		applications: 1, taxpayers: 1, application: "completed@2", selections: 3, evidence: "TURNOVERPROOF=verified:clean",
		types:     "customs_excise=cancelled::false:false,income_tax=active:" + taxToday + ":false:true,paye=active:" + taxToday + ":false:true,vat=approved:" + taxFutureStart + ":true:false,vat=rejected::true:false",
		decisions: 6, typeHistory: 13,
		statusRequest: "vat:approved>cancelled=pending:principal-maker-a:",
	}
	cancelApproved := taxJourneyState{
		applications: 1, taxpayers: 1, application: "completed@2", selections: 3, evidence: "TURNOVERPROOF=verified:clean",
		types:     "customs_excise=cancelled::false:false,income_tax=active:" + taxToday + ":false:true,paye=active:" + taxToday + ":false:true,vat=cancelled:" + taxFutureStart + ":true:false,vat=rejected::true:false",
		decisions: 7, typeHistory: 14,
		statusRequest: "vat:approved>cancelled=approved:principal-maker-a:principal-checker-a",
	}
	reRequested := taxJourneyState{
		applications: 1, taxpayers: 1, application: "completed@2", selections: 3, evidence: "TURNOVERPROOF=verified:clean",
		types:     "customs_excise=cancelled::false:false,income_tax=active:" + taxToday + ":false:true,paye=active:" + taxToday + ":false:true,vat=cancelled:" + taxFutureStart + ":true:false,vat=pending::true:false,vat=rejected::true:false",
		decisions: 7, typeHistory: 15, reservations: 1,
		statusRequest: "vat:approved>cancelled=approved:principal-maker-a:principal-checker-a",
	}

	steps := []struct {
		name string
		act  func(t *testing.T)
		want taxJourneyState
	}{
		{"a payroll headcount above total is refused and names the field", j.taxStepRefusesOvercountedHeadcount, empty},
		{"a voluntary VAT choice without the election is refused", j.taxStepRefusesMissingElection, empty},
		{"the applicant opens a company registration draft", j.taxStepOpensCompanyDraft, draftOpen},
		{"the applicant asks which types may or must be taken", j.taxStepEvaluatesChoices, draftOpen},
		{"the applicant records the chosen types and payroll headcount", j.taxStepRecordsChoices, choicesChosen},
		{"submission without turnover proof is refused", j.taxStepRefusesSubmitWithoutProof, choicesChosen},
		{"the applicant attaches the turnover proof", j.taxStepAttachesProof, proofUploaded},
		{"submission with the proof succeeds", j.taxStepSubmitsWithProof, submitted},
		{"approval before the proof is reviewed is refused", j.taxStepRefusesUnreviewedApproval, submitted},
		{"the checker verifies the turnover proof", j.taxStepVerifiesProof, proofVerified},
		{"approval activates mandatory types and leaves VAT and customs pending", j.taxStepApprovesRegistration, approved},
		{"the list shows the pending types beside the active mandatory ones", j.taxStepListsTaxTypes, approved},
		{"dated membership shows only the active types", j.taxStepReadsMembership, approved},
		{"the owner and a maker cannot reject a pending type", j.taxStepRefusesNonCheckerReject, approved},
		{"rejection without a reason names the field", j.taxStepRefusesMissingRejectReason, approved},
		{"the checker rejects the pending VAT request", j.taxStepRejectsVAT, vatRejected},
		{"a checker cannot withdraw and a blank withdrawal reason names the field", j.taxStepRefusesWithdrawal, vatRejected},
		{"the owner withdraws the pending customs request", j.taxStepWithdrawsCustoms, customsWithdrawn},
		{"after rejection the applicant requests future voluntary VAT", j.taxStepRequestsFutureVAT, futureRequested},
		{"only an independent checker may approve the pending request", j.taxStepRefusesNonCheckerApproval, futureRequested},
		{"the checker approves the future VAT request as approved, not active", j.taxStepApprovesFutureVAT, futureApproved},
		{"a checker cannot propose cancellation and the maker's proposal keeps the type approved", j.taxStepProposesCancellation, cancelProposed},
		{"the owner and maker cannot decide cancellation and a blank decision reason names the field", j.taxStepRefusesCancellationDecision, cancelProposed},
		{"the checker cancels the approved future VAT request", j.taxStepCancelsFutureVAT, cancelApproved},
		{"after cancellation a fresh future VAT request is accepted", j.taxStepRequestsFreshFutureVAT, reRequested},
	}
	for _, step := range steps {
		t.Logf("%s", step.name)
		step.act(t)
		taxAssertSnapshot(t, step.name, j.snapshot(), step.want)
	}
}

func (j *taxJourney) taxStepRefusesOvercountedHeadcount(t *testing.T) {
	t.Helper()
	resp := j.request(http.MethodPost, "/api/v1/parties/drafts", taxTokenApplicant,
		taxChoicesBody(j.profile, map[string]any{"type": "paye", "details": map[string]any{"permanent": 10, "temporary": 5, "total": 12, "pay_day": 31}}))
	taxAssertField(t, "overcounted payroll headcount", resp,
		"/selections/0/details/total", "invalid_headcount", "staff cannot exceed the total")
}

func (j *taxJourney) taxStepRefusesMissingElection(t *testing.T) {
	t.Helper()
	resp := j.request(http.MethodPost, "/api/v1/parties/drafts", taxTokenApplicant,
		taxChoicesBody(j.profile, map[string]any{"type": "vat"}))
	taxAssertField(t, "voluntary VAT without election", resp,
		"/selections/0/voluntary", "voluntary_election_required", "voluntary election is required")
}

func (j *taxJourney) taxStepOpensCompanyDraft(t *testing.T) {
	t.Helper()
	resp := j.request(http.MethodPost, "/api/v1/parties/drafts", taxTokenApplicant, taxChoicesBody(j.profile))
	draft := taxDecode[taxDraftView](t, "create company draft", resp, http.StatusCreated)
	j.draft = draft.Reference
	taxAssertEqual(t, "state", draft.State, "draft")
	taxAssertEqual(t, "revision", draft.Revision, 1)
	taxAssertEqual(t, "owner", draft.Owner, "principal-applicant-1")
	taxAssertEqual(t, "source", draft.Source, "self_service")
	taxAssertEqual(t, "selections", len(draft.Selections), 0)
}

func (j *taxJourney) taxStepEvaluatesChoices(t *testing.T) {
	t.Helper()
	resp := j.request(http.MethodPost, "/api/v1/registrations/"+j.draft+"/selections/evaluate", taxTokenApplicant, `{}`)
	evaluation := taxDecode[taxEvaluationView](t, "evaluate onboarding choices", resp, http.StatusOK)
	taxAssertEqual(t, "pack version", evaluation.PackVersion, "EXAMPLE-1")
	taxAssertEqual(t, "context", evaluation.Context, "onboarding")
	taxAssertEqual(t, "decision count", len(evaluation.Eligibility), 4)
	income := taxFindChoice(t, "evaluation", evaluation.Eligibility, "income_tax")
	taxAssertEqual(t, "income outcome", income.Outcome, "directly_eligible")
	taxAssertEqual(t, "income rule", income.RuleID, "tax.income_tax")
	taxAssertEqual(t, "income start", income.RequestedStart, "on_completion")
	taxAssertTrue(t, "income resident reason", slices.Contains(income.Reasons, "resident"))
	vat := taxFindChoice(t, "evaluation", evaluation.Eligibility, "vat")
	taxAssertEqual(t, "VAT outcome", vat.Outcome, "voluntary_only")
	taxAssertEqual(t, "VAT rule", vat.RuleID, "tax.vat")
	taxAssertEqual(t, "VAT start", vat.RequestedStart, "on_completion")
	taxAssertTrue(t, "VAT election reason", slices.Contains(vat.Reasons, "voluntary_election_required"))
	taxAssertTrue(t, "VAT band reason", slices.Contains(vat.Reasons, "turnover_in_voluntary_band"))
	taxAssertEqual(t, "VAT voluntary required", vat.VoluntaryRequired, true)
	taxAssertEqual(t, "VAT required evidence", fmt.Sprint(vat.RequiredEvidence), "[[TURNOVERPROOF]]")
	paye := taxFindChoice(t, "evaluation", evaluation.Eligibility, "paye")
	taxAssertEqual(t, "PAYE outcome", paye.Outcome, "directly_eligible")
	taxAssertTrue(t, "PAYE employee reason", slices.Contains(paye.Reasons, "employees_present"))
	customs := taxFindChoice(t, "evaluation", evaluation.Eligibility, "customs_excise")
	taxAssertEqual(t, "customs outcome", customs.Outcome, "directly_eligible")
	taxAssertTrue(t, "customs trade reason", slices.Contains(customs.Reasons, "trade_intent"))
	audits := taxScalarInt(t, j.a, `SELECT count(*) FROM audit_record WHERE action = 'protected_read' AND actor = 'principal-applicant-1' AND target = $1 AND reason = 'tax_choice_evaluation'`, j.draft)
	taxAssertEqual(t, "evaluation read audits", audits, int64(1))
}

func (j *taxJourney) taxStepRecordsChoices(t *testing.T) {
	t.Helper()
	resp := j.request(http.MethodPut, "/api/v1/parties/drafts/"+j.draft, taxTokenApplicant,
		taxMustJSON(map[string]any{"revision": 1, "profile": j.profile, "selections": taxValidSelections}))
	draft := taxDecode[taxDraftView](t, "revise selections", resp, http.StatusOK)
	taxAssertEqual(t, "revision", draft.Revision, 2)
	taxAssertEqual(t, "selection count", len(draft.Selections), 3)
	vat := taxFindChoice(t, "revised draft", draft.Selections, "vat")
	taxAssertEqual(t, "VAT voluntary", vat.Voluntary, true)
	taxAssertEqual(t, "VAT requested start", vat.RequestedStart, "on_completion")
	paye := taxFindChoice(t, "revised draft", draft.Selections, "paye")
	taxAssertTrue(t, "payroll details captured", paye.Details != nil && paye.Details.Total != nil && *paye.Details.Total == 17 &&
		paye.Details.Permanent != nil && *paye.Details.Permanent == 10 && paye.Details.Temporary != nil && *paye.Details.Temporary == 7 &&
		paye.Details.PayDay != nil && *paye.Details.PayDay == 31)
	vatDecision := taxFindChoice(t, "revised eligibility", draft.Eligibility, "vat")
	taxAssertEqual(t, "revised VAT outcome", vatDecision.Outcome, "voluntary_only")
	taxAssertEqual(t, "revised VAT evidence", fmt.Sprint(vatDecision.RequiredEvidence), "[[TURNOVERPROOF]]")
}

func (j *taxJourney) taxStepRefusesSubmitWithoutProof(t *testing.T) {
	t.Helper()
	resp := j.request(http.MethodPost, "/api/v1/registrations/"+j.draft+"/submit", taxTokenApplicant, `{"revision":2}`)
	taxAssertField(t, "submit without turnover proof", resp,
		"/evidence", "missing_evidence", "TURNOVERPROOF")
	rows := taxScalarInt(t, j.a, `SELECT count(*) FROM history_record WHERE target = $1 AND action = 'application_submitted'`, j.draft)
	taxAssertEqual(t, "submission history rows", rows, int64(0))
}

func (j *taxJourney) taxStepAttachesProof(t *testing.T) {
	t.Helper()
	resp := j.request(http.MethodPost, "/api/v1/parties/drafts/"+j.draft+"/evidence", taxTokenApplicant,
		taxMustJSON(map[string]any{"revision": 2, "reference": "TURNOVERPROOF", "media_type": "application/pdf", "content": []byte("%PDF-1.7\nscan\n%%EOF")}))
	attachment := taxDecode[taxAttachmentView](t, "upload turnover proof", resp, http.StatusCreated)
	taxAssertEqual(t, "attachment reference", attachment.Reference, "TURNOVERPROOF")
	taxAssertEqual(t, "attachment revision", attachment.Revision, 2)
	taxAssertEqual(t, "attachment version", attachment.Version, 1)
	taxAssertEqual(t, "attachment review state", attachment.ReviewState, "attached")
	taxAssertEqual(t, "attachment clean", attachment.Verified, true)
	taxAssertTrue(t, "attachment digest recorded", len(attachment.SHA256) == 64)
}

func (j *taxJourney) taxStepSubmitsWithProof(t *testing.T) {
	t.Helper()
	resp := j.request(http.MethodPost, "/api/v1/registrations/"+j.draft+"/submit", taxTokenApplicant, `{"revision":2}`)
	app := taxDecode[taxApplicationView](t, "submit with proof", resp, http.StatusOK)
	taxAssertEqual(t, "state", app.State, "submitted")
	taxAssertEqual(t, "revision", app.Revision, 2)
	taxAssertTrue(t, "no taxpayer before approval", app.Taxpayer == nil && app.Party == "")
	taxAssertEqual(t, "no type registrations before approval", len(app.TypeRegistrations), 0)
}

func (j *taxJourney) taxStepRefusesUnreviewedApproval(t *testing.T) {
	t.Helper()
	resp := j.request(http.MethodPost, "/api/v1/registrations/"+j.draft+"/approve", taxTokenChecker, `{"revision":2}`)
	taxAssertField(t, "approve before proof review", resp,
		"/evidence", "review_required", "TURNOVERPROOF")
	taxAssertEqual(t, "type rows after refused approval", taxScalarInt(t, j.a, `SELECT count(*) FROM type_registration`), int64(0))
}

func (j *taxJourney) taxStepVerifiesProof(t *testing.T) {
	t.Helper()
	resp := j.request(http.MethodPost, "/api/v1/parties/drafts/"+j.draft+"/evidence/TURNOVERPROOF", taxTokenChecker,
		taxMustJSON(map[string]any{"revision": 2, "version": 1, "action": "verify"}))
	attachment := taxDecode[taxAttachmentView](t, "verify turnover proof", resp, http.StatusOK)
	taxAssertEqual(t, "review state", attachment.ReviewState, "verified")
	taxAssertEqual(t, "clean", attachment.Verified, true)
}

func (j *taxJourney) taxStepApprovesRegistration(t *testing.T) {
	t.Helper()
	resp := j.request(http.MethodPost, "/api/v1/registrations/"+j.draft+"/approve", taxTokenChecker, `{"revision":2}`)
	app := taxDecode[taxApplicationView](t, "approve registration", resp, http.StatusOK)
	taxAssertEqual(t, "state", app.State, "completed")
	taxAssertTrue(t, "taxpayer issued", app.Taxpayer != nil && len(app.Taxpayer.TIN) == 9 &&
		app.Taxpayer.Status == "active" && app.Taxpayer.RegisteredOn == taxToday && app.Party != "" && app.TaxpayerRef != "")
	taxAssertEqual(t, "type count", len(app.TypeRegistrations), 4)
	j.tin, j.taxpayer = app.Taxpayer.TIN, app.TaxpayerRef

	income := taxFindType(t, "approved registration", app.TypeRegistrations, "income_tax")
	taxAssertEqual(t, "income state", income.State, "active")
	taxAssertEqual(t, "income effective start", income.EffectiveStart, taxToday)
	taxAssertEqual(t, "income frequency", income.Frequency, "annual")
	taxAssertEqual(t, "income source", income.SourceApplication, j.draft)
	taxAssertEqual(t, "income requester", income.Requester, "principal-applicant-1")
	taxAssertEqual(t, "income history", strings.Join(taxHistoryActions(income), ","), "type_registration_requested,type_registration_approved,type_registration_activated")

	paye := taxFindType(t, "approved registration", app.TypeRegistrations, "paye")
	taxAssertEqual(t, "PAYE state", paye.State, "active")
	taxAssertEqual(t, "PAYE effective start", paye.EffectiveStart, taxToday)
	taxAssertEqual(t, "PAYE frequency", paye.Frequency, "monthly")
	taxAssertEqual(t, "PAYE source", paye.SourceApplication, j.draft)
	taxAssertTrue(t, "PAYE headcount stored", paye.Details != nil && paye.Details.Total != nil && *paye.Details.Total == 17 &&
		paye.Details.Permanent != nil && *paye.Details.Permanent == 10 && paye.Details.Temporary != nil && *paye.Details.Temporary == 7)
	taxAssertEqual(t, "PAYE decisions", len(paye.Decisions), 1)
	taxAssertEqual(t, "PAYE decision", paye.Decisions[0].Action+":"+paye.Decisions[0].Actor, "approved:principal-checker-a")

	vat := taxFindType(t, "approved registration", app.TypeRegistrations, "vat")
	taxAssertEqual(t, "VAT state", vat.State, "pending")
	taxAssertEqual(t, "VAT voluntary", vat.Voluntary, true)
	taxAssertEqual(t, "VAT source", vat.SourceApplication, j.draft)
	taxAssertEqual(t, "VAT requested start", vat.RequestedStart, taxToday)
	taxAssertEqual(t, "VAT history", strings.Join(taxHistoryActions(vat), ","), "type_registration_requested")
	taxAssertEqual(t, "VAT decisions", len(vat.Decisions), 0)

	customs := taxFindType(t, "approved registration", app.TypeRegistrations, "customs_excise")
	taxAssertEqual(t, "customs state", customs.State, "pending")
	taxAssertEqual(t, "customs source", customs.SourceApplication, j.draft)
	taxAssertEqual(t, "customs history", strings.Join(taxHistoryActions(customs), ","), "type_registration_requested")
}

func (j *taxJourney) taxStepListsTaxTypes(t *testing.T) {
	t.Helper()
	resp := j.request(http.MethodGet, "/api/v1/taxpayers/"+j.tin+"/tax-types", taxTokenApplicant, "")
	registrations := taxDecode[[]taxTypeView](t, "list tax types", resp, http.StatusOK)
	taxAssertEqual(t, "listed types", len(registrations), 4)
	for code, wantState := range map[string]string{"income_tax": "active", "paye": "active", "vat": "pending", "customs_excise": "pending"} {
		reg := taxFindType(t, "listed types", registrations, code)
		taxAssertEqual(t, code+" state", reg.State, wantState)
	}
}

func (j *taxJourney) taxStepReadsMembership(t *testing.T) {
	t.Helper()
	resp := j.request(http.MethodGet, "/api/v1/taxpayers/"+j.tin+"/membership?date="+taxToday, taxTokenApplicant, "")
	memberships := taxDecode[[]taxTypeView](t, "dated membership", resp, http.StatusOK)
	taxAssertEqual(t, "membership count", len(memberships), 2)
	for _, reg := range memberships {
		taxAssertTrue(t, "membership active "+reg.Type, (reg.Type == "income_tax" || reg.Type == "paye") && reg.State == "active")
	}
}

func (j *taxJourney) taxStepRefusesNonCheckerReject(t *testing.T) {
	t.Helper()
	for _, token := range []string{taxTokenApplicant, taxTokenMaker} {
		resp := j.request(http.MethodPost, "/api/v1/taxpayers/"+j.tin+"/tax-types/"+taxPendingRef(t, j, "vat")+"/reject", token,
			`{"revision":1,"reason":"cannot decide"}`)
		taxAssertStatus(t, "non-checker cannot reject", resp)
	}
}

func (j *taxJourney) taxStepRefusesMissingRejectReason(t *testing.T) {
	t.Helper()
	ref := taxPendingRef(t, j, "vat")
	missing := j.request(http.MethodPost, "/api/v1/taxpayers/"+j.tin+"/tax-types/"+ref+"/reject", taxTokenChecker, `{"revision":1}`)
	taxAssertField(t, "reject without reason", missing, "/reason", "missing", "reason is required")
	blank := j.request(http.MethodPost, "/api/v1/taxpayers/"+j.tin+"/tax-types/"+ref+"/reject", taxTokenChecker, `{"revision":1,"reason":"  "}`)
	taxAssertField(t, "reject with blank reason", blank, "/reason", "blank", "reason must not be blank")
}

func (j *taxJourney) taxStepRejectsVAT(t *testing.T) {
	t.Helper()
	ref := taxPendingRef(t, j, "vat")
	resp := j.request(http.MethodPost, "/api/v1/taxpayers/"+j.tin+"/tax-types/"+ref+"/reject", taxTokenChecker,
		`{"revision":1,"reason":"turnover proof does not support voluntary election"}`)
	reg := taxDecode[taxTypeView](t, "reject pending VAT", resp, http.StatusOK)
	taxAssertEqual(t, "state", reg.State, "rejected")
	taxAssertEqual(t, "decisions", len(reg.Decisions), 1)
	taxAssertEqual(t, "decision", reg.Decisions[0].Action+":"+reg.Decisions[0].Actor+":"+reg.Decisions[0].Reason,
		"rejected:principal-checker-a:turnover proof does not support voluntary election")
	taxAssertEqual(t, "history", strings.Join(taxHistoryActions(reg), ","), "type_registration_requested,type_registration_rejected")
}

func (j *taxJourney) taxStepRefusesWithdrawal(t *testing.T) {
	t.Helper()
	ref := taxPendingRef(t, j, "customs_excise")
	forbidden := j.request(http.MethodPost, "/api/v1/taxpayers/"+j.tin+"/tax-types/"+ref+"/withdraw", taxTokenChecker,
		`{"revision":1,"reason":"checker cannot withdraw"}`)
	taxAssertStatus(t, "checker cannot withdraw", forbidden)
	blank := j.request(http.MethodPost, "/api/v1/taxpayers/"+j.tin+"/tax-types/"+ref+"/withdraw", taxTokenApplicant,
		`{"revision":1,"reason":" "}`)
	taxAssertField(t, "withdraw with blank reason", blank, "/reason", "blank", "reason must not be blank")
}

func (j *taxJourney) taxStepWithdrawsCustoms(t *testing.T) {
	t.Helper()
	ref := taxPendingRef(t, j, "customs_excise")
	resp := j.request(http.MethodPost, "/api/v1/taxpayers/"+j.tin+"/tax-types/"+ref+"/withdraw", taxTokenApplicant,
		`{"revision":1,"reason":"not trading after all"}`)
	reg := taxDecode[taxTypeView](t, "withdraw pending customs", resp, http.StatusOK)
	taxAssertEqual(t, "state", reg.State, "cancelled")
	taxAssertEqual(t, "type", reg.Type, "customs_excise")
	taxAssertEqual(t, "decisions", len(reg.Decisions), 1)
	taxAssertEqual(t, "decision", reg.Decisions[0].Action+":"+reg.Decisions[0].Actor+":"+reg.Decisions[0].Reason,
		"withdrawn:principal-applicant-1:not trading after all")
	taxAssertEqual(t, "history", strings.Join(taxHistoryActions(reg), ","), "type_registration_requested,type_registration_withdrawn")
}

func (j *taxJourney) taxStepRequestsFutureVAT(t *testing.T) {
	t.Helper()
	resp := j.request(http.MethodPost, "/api/v1/taxpayers/"+j.tin+"/tax-types", taxTokenApplicant,
		fmt.Sprintf(`{"selections":[{"type":"vat","voluntary":true,"requested_start":%q}]}`, taxFutureStart))
	batch := taxDecode[taxBatchView](t, "request future VAT", resp, http.StatusOK)
	taxAssertEqual(t, "batch taxpayer", batch.Taxpayer, j.taxpayer)
	taxAssertEqual(t, "batch TIN", batch.TIN, j.tin)
	taxAssertEqual(t, "registration count", len(batch.Registrations), 1)
	j.futureRef = batch.Registrations[0].Reference
	taxAssertEqual(t, "state", batch.Registrations[0].State, "pending")
	taxAssertEqual(t, "requested start", batch.Registrations[0].RequestedStart, taxFutureStart)
	taxAssertEqual(t, "voluntary", batch.Registrations[0].Voluntary, true)
}

func (j *taxJourney) taxStepRefusesNonCheckerApproval(t *testing.T) {
	t.Helper()
	for _, token := range []string{taxTokenApplicant, taxTokenMaker, taxTokenSupervisor} {
		resp := j.request(http.MethodPost, "/api/v1/taxpayers/"+j.tin+"/tax-types/"+j.futureRef+"/approve", token, `{"revision":1}`)
		taxAssertStatus(t, "non-checker tier cannot approve", resp)
	}
}

func (j *taxJourney) taxStepApprovesFutureVAT(t *testing.T) {
	t.Helper()
	resp := j.request(http.MethodPost, "/api/v1/taxpayers/"+j.tin+"/tax-types/"+j.futureRef+"/approve", taxTokenChecker, `{"revision":1}`)
	reg := taxDecode[taxTypeView](t, "approve future VAT", resp, http.StatusOK)
	taxAssertEqual(t, "state", reg.State, "approved")
	taxAssertEqual(t, "effective start", reg.EffectiveStart, taxFutureStart)
	taxAssertEqual(t, "frequency before activation", reg.Frequency, "")
	taxAssertEqual(t, "history", strings.Join(taxHistoryActions(reg), ","), "type_registration_requested,type_registration_approved")
	memberships := taxDecode[[]taxTypeView](t, "membership before future start",
		j.request(http.MethodGet, "/api/v1/taxpayers/"+j.tin+"/membership?date="+taxToday, taxTokenApplicant, ""), http.StatusOK)
	taxAssertEqual(t, "membership before future start", len(memberships), 2)
}

func (j *taxJourney) taxStepProposesCancellation(t *testing.T) {
	t.Helper()
	forbidden := j.request(http.MethodPost, "/api/v1/taxpayers/"+j.tin+"/tax-types/"+j.futureRef+"/status-requests", taxTokenChecker,
		`{"revision":1,"proposed_state":"cancelled","reason":"checker cannot propose"}`)
	taxAssertStatus(t, "checker cannot propose cancellation", forbidden)
	resp := j.request(http.MethodPost, "/api/v1/taxpayers/"+j.tin+"/tax-types/"+j.futureRef+"/status-requests", taxTokenMaker,
		`{"revision":1,"proposed_state":"cancelled","reason":"approved in error"}`)
	proposal := taxDecode[taxStatusRequestView](t, "propose cancellation", resp, http.StatusOK)
	j.statusRef = proposal.Reference
	taxAssertEqual(t, "registration", proposal.Registration, j.futureRef)
	taxAssertEqual(t, "previous state", proposal.PreviousState, "approved")
	taxAssertEqual(t, "proposed state", proposal.ProposedState, "cancelled")
	taxAssertEqual(t, "reason", proposal.Reason, "approved in error")
	taxAssertEqual(t, "maker", proposal.Maker, "principal-maker-a")
	taxAssertEqual(t, "decision state", proposal.DecisionState, "pending")
	taxAssertEqual(t, "target revision", proposal.TargetRevision, 1)
}

func (j *taxJourney) taxStepRefusesCancellationDecision(t *testing.T) {
	t.Helper()
	for _, token := range []string{taxTokenApplicant, taxTokenMaker} {
		resp := j.request(http.MethodPost, "/api/v1/type-status-requests/"+j.statusRef+"/approve", token,
			`{"revision":1,"reason":"cannot decide"}`)
		taxAssertStatus(t, "non-checker cannot decide cancellation", resp)
	}
	blank := j.request(http.MethodPost, "/api/v1/taxpayers/"+j.tin+"/tax-types/"+j.futureRef+"/status-requests/"+j.statusRef+"/approve",
		taxTokenChecker, `{"revision":1,"reason":" "}`)
	taxAssertField(t, "cancel with blank reason", blank, "/reason", "blank", "reason must not be blank")
}

func (j *taxJourney) taxStepCancelsFutureVAT(t *testing.T) {
	t.Helper()
	resp := j.request(http.MethodPost, "/api/v1/taxpayers/"+j.tin+"/tax-types/"+j.futureRef+"/status-requests/"+j.statusRef+"/approve",
		taxTokenChecker, `{"revision":1,"reason":"cancellation confirmed"}`)
	reg := taxDecode[taxTypeView](t, "cancel approved future VAT", resp, http.StatusOK)
	taxAssertEqual(t, "state", reg.State, "cancelled")
	taxAssertEqual(t, "decisions", len(reg.Decisions), 3)
	last := reg.Decisions[len(reg.Decisions)-1]
	taxAssertEqual(t, "cancellation decision", last.Action+":"+last.Actor+":"+last.Reason,
		"withdrawn:principal-checker-a:cancellation confirmed")
	taxAssertEqual(t, "history", strings.Join(taxHistoryActions(reg), ","),
		"type_registration_requested,type_registration_approved,type_status_proposed,type_registration_withdrawn")
	taxAssertEqual(t, "status requests", len(reg.StatusRequests), 1)
	status := reg.StatusRequests[0]
	taxAssertEqual(t, "status decision", status.DecisionState+":"+status.DecidedBy+":"+status.DecisionReason,
		"approved:principal-checker-a:cancellation confirmed")
}

func (j *taxJourney) taxStepRequestsFreshFutureVAT(t *testing.T) {
	t.Helper()
	resp := j.request(http.MethodPost, "/api/v1/taxpayers/"+j.tin+"/tax-types", taxTokenApplicant,
		fmt.Sprintf(`{"selections":[{"type":"vat","voluntary":true,"requested_start":%q}]}`, taxFutureStart))
	batch := taxDecode[taxBatchView](t, "re-request future VAT", resp, http.StatusOK)
	taxAssertEqual(t, "registration count", len(batch.Registrations), 1)
	taxAssertTrue(t, "fresh reference", batch.Registrations[0].Reference != j.futureRef)
	taxAssertEqual(t, "state", batch.Registrations[0].State, "pending")
}

func taxPendingRef(t *testing.T, j *taxJourney, code string) string {
	t.Helper()
	resp := j.request(http.MethodGet, "/api/v1/taxpayers/"+j.tin+"/tax-types", taxTokenApplicant, "")
	registrations := taxDecode[[]taxTypeView](t, "find pending "+code, resp, http.StatusOK)
	for _, reg := range registrations {
		if reg.Type == code && reg.State == "pending" {
			return reg.Reference
		}
	}
	t.Fatalf("no pending %s registration in %+v", code, registrations)
	return ""
}
