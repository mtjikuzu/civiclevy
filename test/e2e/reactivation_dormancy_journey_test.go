package e2e

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

// lifecycleJourneyState is the durable state the reactivation and dormancy
// journeys check after every HTTP step: the taxpayer row and revision, every
// parent and type status request, the type rows, lifecycle history and
// decisions, qualifying activity, and suspension clearance cases.
type lifecycleJourneyState struct {
	Taxpayer     string
	Requests     string
	TypeRequests string
	Types        string
	Cases        string
	History      string
	Decisions    string
	Activity     string
}

type typeStatusProposalView struct {
	Reference           string `json:"reference"`
	Registration        string `json:"registration"`
	TargetRevision      int    `json:"target_revision"`
	PreviousState       string `json:"previous_state"`
	ProposedState       string `json:"proposed_state"`
	Reason              string `json:"reason"`
	SupportingReference string `json:"supporting_reference"`
	EventDate           string `json:"event_date"`
	Maker               string `json:"maker"`
	DecisionState       string `json:"decision_state"`
}

type typeSuspensionClearanceView struct {
	Status              string   `json:"status"`
	CaseReference       string   `json:"case_reference"`
	CaseState           string   `json:"case_state"`
	GatesPassed         []string `json:"gates_passed"`
	GatesOutstanding    []string `json:"gates_outstanding"`
	SuspensionPermitted bool     `json:"suspension_permitted"`
}

type typeRegistrationWithSuspension struct {
	Reference      string                       `json:"reference"`
	Taxpayer       string                       `json:"taxpayer"`
	Type           string                       `json:"type"`
	State          string                       `json:"state"`
	EffectiveStart string                       `json:"effective_start"`
	EffectiveDate  string                       `json:"effective_date"`
	Revision       int                          `json:"revision"`
	Suspension     *typeSuspensionClearanceView `json:"suspension"`
}

type suspensionCheckView struct {
	Kind    string `json:"kind"`
	Outcome string `json:"outcome"`
}

type suspensionCaseView struct {
	Reference    string                `json:"reference"`
	Registration string                `json:"registration"`
	TaxType      string                `json:"tax_type"`
	State        string                `json:"state"`
	Revision     int                   `json:"revision"`
	Supervisor   string                `json:"supervisor"`
	FinalChecker string                `json:"final_checker"`
	Checks       []suspensionCheckView `json:"checks"`
}

type lifecyclePermission struct {
	Type           string `json:"type"`
	Registration   string `json:"registration"`
	Date           string `json:"date"`
	ParentState    string `json:"parent_state"`
	TypeState      string `json:"type_state"`
	EffectiveState string `json:"effective_state"`
	Allowed        bool   `json:"allowed"`
	Reason         string `json:"reason"`
}

type lifecyclePermissionsView struct {
	Taxpayer          string                `json:"taxpayer"`
	TIN               string                `json:"tin"`
	Date              string                `json:"date"`
	ParentState       string                `json:"parent_state"`
	ParentRestriction string                `json:"parent_restriction"`
	Permissions       []lifecyclePermission `json:"permissions"`
}

type lifecycleStatusView struct {
	Taxpayer         string                `json:"taxpayer"`
	TIN              string                `json:"tin"`
	Status           string                `json:"status"`
	Revision         int                   `json:"revision"`
	Date             string                `json:"date"`
	EffectiveDate    string                `json:"effective_date"`
	LastActivityDate string                `json:"last_activity_date"`
	ActivityDate     string                `json:"activity_date"`
	InactiveDays     int                   `json:"inactive_days"`
	ReadOnly         bool                  `json:"read_only"`
	Request          *closureRequestView   `json:"request"`
	Permissions      []lifecyclePermission `json:"effective_permissions"`
}

type dormancyTransitionView struct {
	Taxpayer      string `json:"taxpayer"`
	TIN           string `json:"tin"`
	PreviousState string `json:"previous_state"`
	NextState     string `json:"next_state"`
	ActivityDate  string `json:"activity_date"`
	InactiveDays  int    `json:"inactive_days"`
	EffectiveDate string `json:"effective_date"`
	Revision      int    `json:"revision"`
}

type dormancyDueWorkView struct {
	Date            string                   `json:"date"`
	Day             string                   `json:"day"`
	Dormant         []dormancyTransitionView `json:"dormant"`
	DormantCount    int                      `json:"dormant_count"`
	Exceptions      []json.RawMessage        `json:"exceptions"`
	ExceptionCount  int                      `json:"exception_count"`
	SkippedActivity int                      `json:"skipped_activity"`
	SkippedPending  int                      `json:"skipped_pending"`
}

type lifecycleStep struct {
	name string
	act  func(t *testing.T)
	want func() lifecycleJourneyState
}

type lifecyclePermissionExpectation struct {
	parent      string
	restriction string
	typeName    string
	typeState   string
	effective   string
	reason      string
	allowed     bool
}

func lifecycleSnapshot(t *testing.T, a *app, taxpayerRef string) lifecycleJourneyState {
	t.Helper()
	return lifecycleJourneyState{
		Taxpayer: readJSONString(t, a.store,
			`SELECT status || ':' || revision FROM taxpayer WHERE reference = $1`, taxpayerRef),
		Requests: readJSONString(t, a.store,
			`SELECT COALESCE(string_agg(decision_state || ':' || proposed_state || ':' ||
			        maker || ':' || COALESCE(decided_by, '') || ':' ||
			        COALESCE(to_char(effective_date, 'YYYY-MM-DD'), ''), ',' ORDER BY created_at, reference), '')
			 FROM taxpayer_status_request WHERE taxpayer = $1`, taxpayerRef),
		TypeRequests: readJSONString(t, a.store,
			`SELECT COALESCE(string_agg(s.decision_state || ':' || s.proposed_state || ':' ||
			        s.maker || ':' || COALESCE(s.decided_by, ''), ',' ORDER BY s.created_at, s.reference), '')
			 FROM type_registration_status_request s
			 JOIN type_registration r ON r.reference = s.registration
			 WHERE r.taxpayer = $1`, taxpayerRef),
		Types: readJSONString(t, a.store,
			`SELECT COALESCE(string_agg(type || '=' || state || ':' ||
			        COALESCE(to_char(effective_start, 'YYYY-MM-DD'), '') || ':' ||
			        COALESCE(to_char(effective_end, 'YYYY-MM-DD'), ''), ',' ORDER BY type, requested_at), '')
			 FROM type_registration WHERE taxpayer = $1`, taxpayerRef),
		Cases: readJSONString(t, a.store,
			`SELECT COALESCE(string_agg(c.tax_type || '=' || c.state, ',' ORDER BY c.reference), '')
			 FROM suspension_case c
			 JOIN type_registration r ON r.reference = c.registration
			 WHERE r.taxpayer = $1`, taxpayerRef),
		History: readJSONString(t, a.store,
			`SELECT COALESCE(string_agg(action, ',' ORDER BY id), '')
			 FROM history_record
			 WHERE target = $1 AND action IN ('taxpayer_status_proposed', 'taxpayer_suspended',
			       'taxpayer_reactivated', 'taxpayer_dormant')`, taxpayerRef),
		Decisions: readJSONString(t, a.store,
			`SELECT COALESCE(string_agg(action || '@' || actor, ',' ORDER BY id), '')
			 FROM taxpayer_status_decision WHERE target = $1 AND action IN
			       ('status_proposed', 'suspended', 'reactivated', 'dormant')`, taxpayerRef),
		Activity: readJSONString(t, a.store,
			`SELECT COALESCE(string_agg(kind || ':' || to_char(activity_date, 'YYYY-MM-DD'), ',' ORDER BY id), '')
			 FROM taxpayer_activity WHERE taxpayer = $1`, taxpayerRef),
	}
}

func runLifecycleSteps(t *testing.T, steps []lifecycleStep, snapshot func(*testing.T) lifecycleJourneyState) {
	t.Helper()
	for _, step := range steps {
		t.Logf("%s", step.name)
		step.act(t)
		if got, want := snapshot(t), step.want(); got != want {
			t.Fatalf("%s state = %+v, want %+v", step.name, got, want)
		}
	}
}

func lifecycleRequest(t *testing.T, a *app, step, method, path, token string, body any) httpResult {
	t.Helper()
	var payload string
	if body != nil {
		payload = journeyBody(t, step, body)
	}
	return journeyCall(t, a, step, method, path, token, payload)
}

func lifecycleStatusRequestsPath(tin string) string {
	return "/api/v1/taxpayers/" + tin + "/status-requests"
}

func lifecycleStatusDecisionPath(tin, reference string) string {
	return lifecycleStatusRequestsPath(tin) + "/" + reference + "/approve"
}

func lifecycleTypeStatusRequestsPath(tin, registration string) string {
	return "/api/v1/taxpayers/" + tin + "/tax-types/" + registration + "/status-requests"
}

func lifecycleTypeStatusDecisionPath(tin, registration, reference, action string) string {
	return lifecycleTypeStatusRequestsPath(tin, registration) + "/" + reference + "/" + action
}

func lifecycleProposalBody(revision int, proposed, reason, proof, eventDate string) map[string]any {
	body := map[string]any{"revision": revision, "proposed_state": proposed, "reason": reason}
	if proof != "" {
		body["supporting_reference"] = proof
	}
	if eventDate != "" {
		body["event_date"] = eventDate
	}
	return body
}

func lifecycleDecisionBody(revision int, reason string) map[string]any {
	return map[string]any{"revision": revision, "reason": reason}
}

func lifecycleRequestAndApproveType(t *testing.T, a *app, tin, owner, checker, taxType, day string) typeRegistrationWithSuspension {
	t.Helper()
	step := "request " + taxType
	requested := lifecycleRequest(t, a, step, http.MethodPost, "/api/v1/taxpayers/"+tin+"/tax-types", owner,
		map[string]any{"selections": []any{map[string]any{"type": taxType, "requested_start": day}}})
	journeyStatus(t, step, requested, http.StatusOK)
	var batch typeRegistrationBatch
	journeyDecode(t, step, requested, &batch)
	if len(batch.Registrations) != 1 || batch.Registrations[0].Type != taxType ||
		batch.Registrations[0].State != "pending" {
		t.Fatalf("%s batch = %+v, want one pending %s", step, batch, taxType)
	}
	return lifecycleApproveType(t, a, tin, checker, batch.Registrations[0].Reference, step)
}

func lifecycleApproveType(t *testing.T, a *app, tin, checker, reference, step string) typeRegistrationWithSuspension {
	t.Helper()
	approved := lifecycleRequest(t, a, "approve "+step, http.MethodPost,
		"/api/v1/taxpayers/"+tin+"/tax-types/"+reference+"/approve", checker,
		map[string]any{"revision": 1})
	journeyStatus(t, "approve "+step, approved, http.StatusOK)
	var registration typeRegistrationWithSuspension
	journeyDecode(t, "approve "+step, approved, &registration)
	return registration
}

func lifecycleProposeTypeSuspension(t *testing.T, a *app, tin, maker, reference, day string) typeStatusProposalView {
	t.Helper()
	step := "propose tax type suspension"
	resp := lifecycleRequest(t, a, step, http.MethodPost, lifecycleTypeStatusRequestsPath(tin, reference), maker,
		lifecycleProposalBody(1, "suspended", "compliance grounds", "", day))
	journeyStatus(t, step, resp, http.StatusOK)
	var proposal typeStatusProposalView
	journeyDecode(t, step, resp, &proposal)
	if proposal.Reference == "" || proposal.Registration != reference ||
		proposal.PreviousState != "active" || proposal.ProposedState != "suspended" ||
		proposal.DecisionState != "pending" || proposal.Maker != "principal-maker-a" {
		t.Fatalf("%s = %+v", step, proposal)
	}
	return proposal
}

func lifecycleApproveTypeSuspension(t *testing.T, a *app, tin, checker, reference, requestRef string) typeRegistrationWithSuspension {
	t.Helper()
	step := "approve tax type suspension clearance case"
	resp := lifecycleRequest(t, a, step, http.MethodPost,
		lifecycleTypeStatusDecisionPath(tin, reference, requestRef, "approve"), checker,
		lifecycleDecisionBody(1, "clearance required"))
	journeyStatus(t, step, resp, http.StatusOK)
	var registration typeRegistrationWithSuspension
	journeyDecode(t, step, resp, &registration)
	if registration.State != "active" || registration.Suspension == nil ||
		registration.Suspension.Status != "pending_case" ||
		registration.Suspension.CaseState != "opened" ||
		registration.Suspension.CaseReference == "" {
		t.Fatalf("%s = %+v", step, registration)
	}
	return registration
}

func lifecyclePostZeroBalance(t *testing.T, a *app, registration, sourceRevision string) {
	t.Helper()
	step := "post zero balance evidence"
	resp := lifecycleRequest(t, a, step, http.MethodPost,
		"/api/v1/registrations/"+registration+"/balance-snapshots", testTokenService,
		map[string]any{
			"currency": "example", "cutoff": a.clock.Now().UTC().Format(time.RFC3339Nano),
			"source_revision": sourceRevision, "debit": "0", "credit": "0", "reserved_credit": "0",
		})
	journeyStatus(t, step, resp, http.StatusOK)
	var snapshot balanceSnapshotView
	journeyDecode(t, step, resp, &snapshot)
	if snapshot.Registration != registration || snapshot.TaxType != "vat" ||
		snapshot.Amount != "0.00" || snapshot.AvailableCredit != "0.00" {
		t.Fatalf("%s = %+v", step, snapshot)
	}
}

func lifecycleRecordSuspensionGates(t *testing.T, a *app, caseRef, actor string) {
	t.Helper()
	gates := []struct {
		kind  string
		state string
	}{
		{"open_cases", "checks_recorded"},
		{"unposted_returns", "checks_recorded"},
		{"balances", "cleared"},
	}
	for _, gate := range gates {
		step := "record suspension gate " + gate.kind
		resp := lifecycleRequest(t, a, step, http.MethodPost,
			"/api/v1/suspension-cases/"+caseRef+"/checks/"+gate.kind, actor,
			map[string]any{"outcome": "passed"})
		journeyStatus(t, step, resp, http.StatusOK)
		var view suspensionCaseView
		journeyDecode(t, step, resp, &view)
		if view.Reference != caseRef || view.State != gate.state {
			t.Fatalf("%s = %+v, want state %s", step, view, gate.state)
		}
	}
}

func lifecycleExecuteSuspension(t *testing.T, a *app, caseRef, checker string) {
	t.Helper()
	step := "execute tax type suspension"
	resp := lifecycleRequest(t, a, step, http.MethodPost,
		"/api/v1/suspension-cases/"+caseRef+"/approve", checker,
		map[string]any{"reason": "clearance gates passed"})
	journeyStatus(t, step, resp, http.StatusOK)
	var view suspensionCaseView
	journeyDecode(t, step, resp, &view)
	if view.Reference != caseRef || view.State != "executed" ||
		view.Supervisor != "principal-checker-a" || view.FinalChecker != "principal-checker-a2" ||
		len(view.Checks) != 3 {
		t.Fatalf("%s = %+v", step, view)
	}
	for _, check := range view.Checks {
		if check.Outcome != "passed" {
			t.Fatalf("%s check = %+v, want passed", step, check)
		}
	}
}

func lifecycleSuspendVATTypeThroughGates(t *testing.T, a *app, tin, registration, day string) {
	t.Helper()
	proposal := lifecycleProposeTypeSuspension(t, a, tin, testTokenMakerA, registration, day)
	approval := lifecycleApproveTypeSuspension(t, a, tin, testTokenCheckerA, registration, proposal.Reference)
	caseRef := approval.Suspension.CaseReference
	lifecyclePostZeroBalance(t, a, registration, "suspension-zero-balance")
	lifecycleRecordSuspensionGates(t, a, caseRef, testTokenCheckerA)
	lifecycleExecuteSuspension(t, a, caseRef, testTokenCheckerA2)
}

func lifecycleAssertPermission(t *testing.T, step string, resp httpResult, want lifecyclePermissionExpectation) {
	t.Helper()
	journeyStatus(t, step, resp, http.StatusOK)
	var view lifecyclePermissionsView
	journeyDecode(t, step, resp, &view)
	if view.ParentState != want.parent || view.ParentRestriction != want.restriction ||
		len(view.Permissions) != 1 {
		t.Fatalf("%s = %+v", step, view)
	}
	permission := view.Permissions[0]
	if permission.Type != want.typeName || permission.TypeState != want.typeState ||
		permission.EffectiveState != want.effective || permission.Allowed != want.allowed ||
		permission.Reason != want.reason {
		t.Fatalf("%s permission = %+v", step, permission)
	}
}

func lifecycleProblemField(t *testing.T, step string, resp httpResult, status int, pointer, reason string) {
	t.Helper()
	problem := journeyProblemBody(t, step, resp, status)
	requireJourneyIssue(t, step, problem, pointer, reason)
}

func lifecycleRequestDormancyRun(t *testing.T, a *app) dormancyDueWorkView {
	t.Helper()
	step := "daily due work"
	resp := lifecycleRequest(t, a, step, http.MethodPost, "/api/v1/due-work", testTokenService, map[string]any{})
	journeyStatus(t, step, resp, http.StatusOK)
	var result dormancyDueWorkView
	journeyDecode(t, step, resp, &result)
	return result
}

func lifecycleAmendContactEmail(t *testing.T, a *app, applicant, checker, party string, profile map[string]any) {
	t.Helper()
	amended := map[string]any{}
	for key, value := range profile {
		amended[key] = value
	}
	amended["contact"] = map[string]any{"email": "amended@example.test", "phone": "+12345678"}
	created := lifecycleRequest(t, a, "create contact amendment", http.MethodPost, "/api/v1/parties/drafts", applicant,
		map[string]any{"kind": "organisation", "purpose": "profile_amendment", "profile": amended})
	journeyStatus(t, "create contact amendment", created, http.StatusCreated)
	var draft draftResponse
	journeyDecode(t, "create contact amendment", created, &draft)
	if draft.Reference == "" || draft.Purpose != "profile_amendment" ||
		draft.SubjectParty != party || draft.State != "draft" {
		t.Fatalf("contact amendment draft = %+v", draft)
	}
	submitted := lifecycleRequest(t, a, "submit contact amendment", http.MethodPost,
		"/api/v1/registrations/"+draft.Reference+"/submit", applicant,
		map[string]any{"revision": 1, "one_time_code": "123456"})
	journeyStatus(t, "submit contact amendment", submitted, http.StatusOK)
	var completed applicationResponse
	journeyDecode(t, "submit contact amendment", submitted, &completed)
	if completed.State != "completed" {
		approved := lifecycleRequest(t, a, "approve contact amendment", http.MethodPost,
			"/api/v1/registrations/"+draft.Reference+"/approve", checker,
			map[string]any{"revision": 1, "evidence_references": []string{"COMPANY12345"}})
		journeyStatus(t, "approve contact amendment", approved, http.StatusOK)
		journeyDecode(t, "approve contact amendment", approved, &completed)
	}
	if completed.State != "completed" || completed.Party != party {
		t.Fatalf("approved contact amendment = %+v", completed)
	}
}

// reactivationJourney holds the taxpayer and route references the J46 steps
// share, so each step is a named helper that checks both response and state.
type reactivationJourney struct {
	a                      *app
	fx                     approvedTaxpayer
	taxpayerRef            string
	day0                   time.Time
	vatRef                 string
	incomeRef              string
	typeRequestRef         string
	caseRef                string
	parentRequestRef       string
	reactivationRequestRef string
}

func (j *reactivationJourney) day(offset int) time.Time {
	return j.day0.AddDate(0, 0, offset)
}

func (j *reactivationJourney) dayText(offset int) string {
	return j.day(offset).Format(time.DateOnly)
}

func (j *reactivationJourney) snapshot(t *testing.T) lifecycleJourneyState {
	t.Helper()
	return lifecycleSnapshot(t, j.a, j.taxpayerRef)
}

func (j *reactivationJourney) setupIncome(t *testing.T) {
	t.Helper()
	income := lifecycleRequestAndApproveType(t, j.a, j.fx.TIN, testTokenApplicant1,
		testTokenCheckerA, "income_tax", j.dayText(0))
	if income.State != "active" || income.EffectiveStart != j.dayText(0) {
		t.Fatalf("approved income tax = %+v", income)
	}
	j.incomeRef = income.Reference
}

func (j *reactivationJourney) proposeVATSuspension(t *testing.T) {
	t.Helper()
	j.a.syncFiling(t)
	proposal := lifecycleProposeTypeSuspension(t, j.a, j.fx.TIN, testTokenMakerA, j.vatRef, j.dayText(0))
	j.typeRequestRef = proposal.Reference
	requireJourneyEqual(t, "proposal event date", proposal.EventDate, j.dayText(0))
	requireJourneyEqual(t, "proposal reason", proposal.Reason, "compliance grounds")
}

func (j *reactivationJourney) approveVATSuspension(t *testing.T) {
	t.Helper()
	approval := lifecycleApproveTypeSuspension(t, j.a, j.fx.TIN, testTokenCheckerA,
		j.vatRef, j.typeRequestRef)
	j.caseRef = approval.Suspension.CaseReference
	if len(approval.Suspension.GatesOutstanding) != 3 || len(approval.Suspension.GatesPassed) != 0 {
		t.Fatalf("opened suspension clearance = %+v", approval.Suspension)
	}
}

func (j *reactivationJourney) refuseEarlySuspension(t *testing.T) {
	t.Helper()
	resp := lifecycleRequest(t, j.a, "execute VAT suspension early", http.MethodPost,
		"/api/v1/suspension-cases/"+j.caseRef+"/approve", testTokenCheckerA2,
		map[string]any{"reason": "premature"})
	journeyConflict(t, "execute VAT suspension early", resp, "/clearance", "clearance_blocked")
}

func (j *reactivationJourney) postZeroBalance(t *testing.T) {
	t.Helper()
	lifecyclePostZeroBalance(t, j.a, j.vatRef, "reactivation-zero-balance")
}

func (j *reactivationJourney) recordGates(t *testing.T) {
	t.Helper()
	lifecycleRecordSuspensionGates(t, j.a, j.caseRef, testTokenCheckerA)
}

func (j *reactivationJourney) executeSuspension(t *testing.T) {
	t.Helper()
	lifecycleExecuteSuspension(t, j.a, j.caseRef, testTokenCheckerA2)
}

func (j *reactivationJourney) proposeParentSuspension(t *testing.T) {
	t.Helper()
	j.a.clock.Set(j.day(2))
	resp := lifecycleRequest(t, j.a, "propose parent suspension", http.MethodPost,
		lifecycleStatusRequestsPath(j.fx.TIN), testTokenMakerA,
		lifecycleProposalBody(1, "suspended", "compliance review", "", ""))
	journeyStatus(t, "propose parent suspension", resp, http.StatusOK)
	var request closureRequestView
	journeyDecode(t, "propose parent suspension", resp, &request)
	j.parentRequestRef = request.Reference
	if request.Reference == "" || request.PreviousState != "active" ||
		request.ProposedState != "suspended" || request.DecisionState != "pending" ||
		request.Maker != "principal-maker-a" || request.Reason != "compliance review" ||
		request.Channel != "staff" {
		t.Fatalf("parent suspension proposal = %+v", request)
	}
}

func (j *reactivationJourney) approveParentSuspension(t *testing.T) {
	t.Helper()
	resp := lifecycleRequest(t, j.a, "approve parent suspension", http.MethodPost,
		lifecycleStatusDecisionPath(j.fx.TIN, j.parentRequestRef), testTokenCheckerA,
		lifecycleDecisionBody(1, "suspension verified"))
	journeyStatus(t, "approve parent suspension", resp, http.StatusOK)
	var view lifecycleStatusView
	journeyDecode(t, "approve parent suspension", resp, &view)
	if view.Status != "suspended" || view.Revision != 1 || view.Date != j.dayText(2) ||
		view.Request == nil || view.Request.DecisionState != "approved" ||
		view.Request.DecidedBy != "principal-checker-a" ||
		view.Request.EffectiveDate != j.dayText(2) {
		t.Fatalf("approved parent suspension = %+v", view)
	}
}

func (j *reactivationJourney) refuseSameMakerReactivation(t *testing.T) {
	t.Helper()
	j.a.clock.Set(j.day(3))
	resp := lifecycleRequest(t, j.a, "same maker reactivation", http.MethodPost,
		lifecycleStatusRequestsPath(j.fx.TIN), testTokenMakerA,
		lifecycleProposalBody(1, "active", "suspension resolved", "CURE-1", j.dayText(3)))
	journeyProblem(t, "same maker reactivation", resp, http.StatusForbidden)
}

func (j *reactivationJourney) refuseMissingCureProof(t *testing.T) {
	t.Helper()
	resp := lifecycleRequest(t, j.a, "reactivation without proof", http.MethodPost,
		lifecycleStatusRequestsPath(j.fx.TIN), testTokenMakerA2,
		lifecycleProposalBody(1, "active", "suspension resolved", "", ""))
	problem := journeyProblemBody(t, "reactivation without proof", resp, http.StatusUnprocessableEntity)
	requireJourneyIssue(t, "reactivation missing reference", problem, "/supporting_reference", "missing")
	requireJourneyIssue(t, "reactivation missing event date", problem, "/event_date", "missing")
}

func (j *reactivationJourney) refuseFutureCureProof(t *testing.T) {
	t.Helper()
	resp := lifecycleRequest(t, j.a, "future-dated reactivation proof", http.MethodPost,
		lifecycleStatusRequestsPath(j.fx.TIN), testTokenMakerA2,
		lifecycleProposalBody(1, "active", "suspension resolved", "CURE-1", j.dayText(4)))
	lifecycleProblemField(t, "future-dated reactivation proof", resp,
		http.StatusUnprocessableEntity, "/event_date", "future_date")
}

func (j *reactivationJourney) proposeReactivation(t *testing.T) {
	t.Helper()
	resp := lifecycleRequest(t, j.a, "propose parent reactivation", http.MethodPost,
		lifecycleStatusRequestsPath(j.fx.TIN), testTokenMakerA2,
		lifecycleProposalBody(1, "active", "suspension resolved", "CURE-1", j.dayText(3)))
	journeyStatus(t, "propose parent reactivation", resp, http.StatusOK)
	var request closureRequestView
	journeyDecode(t, "propose parent reactivation", resp, &request)
	j.reactivationRequestRef = request.Reference
	if request.Reference == "" || request.PreviousState != "suspended" ||
		request.ProposedState != "active" || request.DecisionState != "pending" ||
		request.Maker != "principal-maker-a2" || request.SupportingReference != "CURE-1" ||
		request.EventDate != j.dayText(3) || request.Reason != "suspension resolved" {
		t.Fatalf("parent reactivation proposal = %+v", request)
	}
}

func (j *reactivationJourney) approveReactivation(t *testing.T) {
	t.Helper()
	resp := lifecycleRequest(t, j.a, "approve parent reactivation", http.MethodPost,
		lifecycleStatusDecisionPath(j.fx.TIN, j.reactivationRequestRef), testTokenCheckerA,
		lifecycleDecisionBody(1, "independent verification complete"))
	journeyStatus(t, "approve parent reactivation", resp, http.StatusOK)
	var view lifecycleStatusView
	journeyDecode(t, "approve parent reactivation", resp, &view)
	if view.Status != "active" || view.Revision != 1 || view.Date != j.dayText(3) ||
		view.EffectiveDate != j.dayText(3) || view.LastActivityDate != j.dayText(3) ||
		view.InactiveDays != 0 || view.ReadOnly {
		t.Fatalf("reactivated parent view = %+v", view)
	}
	if view.Request == nil || view.Request.DecisionState != "approved" ||
		view.Request.DecidedBy != "principal-checker-a" ||
		view.Request.DecisionReason != "independent verification complete" ||
		view.Request.EffectiveDate != j.dayText(3) {
		t.Fatalf("reactivation decision = %+v", view.Request)
	}
}

func (j *reactivationJourney) assertRestoredPermissions(t *testing.T) {
	t.Helper()
	resp := lifecycleRequest(t, j.a, "restored permissions", http.MethodGet,
		"/api/v1/taxpayers/"+j.fx.TIN+"/effective-permissions?date="+j.dayText(3), testTokenApplicant1, nil)
	journeyStatus(t, "restored permissions", resp, http.StatusOK)
	var view lifecyclePermissionsView
	journeyDecode(t, "restored permissions", resp, &view)
	if view.ParentState != "active" || view.ParentRestriction != "" || len(view.Permissions) != 2 {
		t.Fatalf("restored permissions = %+v", view)
	}
	permissions := map[string]lifecyclePermission{}
	for _, permission := range view.Permissions {
		permissions[permission.Type] = permission
	}
	incomePermission := permissions["income_tax"]
	if !incomePermission.Allowed || incomePermission.EffectiveState != "active" ||
		incomePermission.Reason != "" || incomePermission.TypeState != "active" {
		t.Fatalf("restored income permission = %+v", incomePermission)
	}
	vatPermission := permissions["vat"]
	if vatPermission.Allowed || vatPermission.EffectiveState != "restricted" ||
		vatPermission.Reason != "type_suspended" || vatPermission.TypeState != "suspended" {
		t.Fatalf("restricted VAT permission = %+v", vatPermission)
	}
}

func (j *reactivationJourney) assertFinalRows(t *testing.T) {
	t.Helper()
	requireJourneyEqual(t, "taxpayer suspend history", readJSONCount(t, j.a.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'taxpayer_suspended'`,
		j.taxpayerRef), int64(1))
	requireJourneyEqual(t, "taxpayer reactivate history", readJSONCount(t, j.a.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'taxpayer_reactivated'`,
		j.taxpayerRef), int64(1))
	requireJourneyEqual(t, "taxpayer reactivate decision", readJSONCount(t, j.a.store,
		`SELECT count(*) FROM taxpayer_status_decision WHERE target = $1 AND action = 'reactivated'`,
		j.taxpayerRef), int64(1))
	requireJourneyEqual(t, "suspended VAT type row", readJSONString(t, j.a.store,
		`SELECT state FROM type_registration WHERE reference = $1`, j.vatRef), "suspended")
	requireJourneyEqual(t, "active income type row", readJSONString(t, j.a.store,
		`SELECT state FROM type_registration WHERE reference = $1`, j.incomeRef), "active")
}

// TestReactivateSuspendedCompanyJourneyThroughProductionRoutes follows J46
// over the production router: a company carries VAT and income tax; VAT is
// independently suspended through its three clearance gates; the whole
// taxpayer is suspended; the suspension maker and missing or future-dated cure
// proof are refused without state change; a second maker proposes reactivation
// with proof and an independent checker approves it; only the still-eligible
// income tax permission comes back while suspended VAT stays restricted.
func TestReactivateSuspendedCompanyJourneyThroughProductionRoutes(t *testing.T) {
	t.Parallel()
	a := startAppWithSteppedDelivery(t, newTestDatabase(t, "reactivationjourney").url)
	fx := registerTaxpayerWithVAT(t, a, registrationSetup{Kind: "organisation"})
	j := &reactivationJourney{
		a: a, fx: fx,
		taxpayerRef: readJSONString(t, a.store, `SELECT reference FROM taxpayer WHERE tin = $1`, fx.TIN),
		day0:        a.clock.Now().UTC(),
		vatRef:      fx.VAT.Reference,
	}
	j.setupIncome(t)
	day0Text := j.dayText(0)
	base := lifecycleJourneyState{
		Taxpayer: "active:1",
		Types:    "income_tax=active:" + day0Text + ":,vat=active:" + day0Text + ":",
		Activity: "registration:" + day0Text + ",type_activation:" + day0Text + ",type_activation:" + day0Text,
	}
	vatSuspended := base
	vatSuspended.TypeRequests = "approved:suspended:principal-maker-a:principal-checker-a"
	vatSuspended.Cases = "vat=executed"
	vatSuspended.Types = "income_tax=active:" + day0Text + ":,vat=suspended:" + day0Text + ":"
	parentPending := vatSuspended
	parentPending.Requests = "pending:suspended:principal-maker-a::"
	parentPending.History = "taxpayer_status_proposed"
	parentPending.Decisions = "status_proposed@principal-maker-a"
	parentSuspended := parentPending
	parentSuspended.Taxpayer = "suspended:1"
	parentSuspended.Requests = "approved:suspended:principal-maker-a:principal-checker-a:" + j.dayText(2)
	parentSuspended.History = "taxpayer_status_proposed,taxpayer_suspended"
	parentSuspended.Decisions = "status_proposed@principal-maker-a,suspended@principal-checker-a"
	reactivationPending := parentSuspended
	reactivationPending.Requests = parentSuspended.Requests + ",pending:active:principal-maker-a2::"
	reactivationPending.History = "taxpayer_status_proposed,taxpayer_suspended,taxpayer_status_proposed"
	reactivationPending.Decisions = "status_proposed@principal-maker-a,suspended@principal-checker-a,status_proposed@principal-maker-a2"
	reactivated := reactivationPending
	reactivated.Taxpayer = "active:1"
	reactivated.Requests = parentSuspended.Requests + ",approved:active:principal-maker-a2:principal-checker-a:" + j.dayText(3)
	reactivated.History = "taxpayer_status_proposed,taxpayer_suspended,taxpayer_status_proposed,taxpayer_reactivated"
	reactivated.Decisions = "status_proposed@principal-maker-a,suspended@principal-checker-a,status_proposed@principal-maker-a2,reactivated@principal-checker-a"
	reactivated.Activity = base.Activity + ",taxpayer_reactivation:" + j.dayText(3)

	clearanceOpened := base
	clearanceOpened.TypeRequests = "approved:suspended:principal-maker-a:principal-checker-a"
	clearanceOpened.Cases = "vat=opened"
	clearanceCleared := clearanceOpened
	clearanceCleared.Cases = "vat=cleared"
	steps := []lifecycleStep{
		{"a maker proposes suspending VAT", func(t *testing.T) {
			t.Helper()
			j.proposeVATSuspension(t)
		}, func() lifecycleJourneyState {
			state := base
			state.TypeRequests = "pending:suspended:principal-maker-a:"
			return state
		}},
		{"a checker opens the VAT suspension clearance case", func(t *testing.T) {
			t.Helper()
			j.approveVATSuspension(t)
		}, func() lifecycleJourneyState { return clearanceOpened }},
		{"the final suspension decision is refused before the gates pass", func(t *testing.T) {
			t.Helper()
			j.refuseEarlySuspension(t)
		}, func() lifecycleJourneyState { return clearanceOpened }},
		{"Accounting posts dated zero balance evidence", func(t *testing.T) {
			t.Helper()
			j.postZeroBalance(t)
		}, func() lifecycleJourneyState { return clearanceOpened }},
		{"the three suspension clearance gates pass", func(t *testing.T) {
			t.Helper()
			j.recordGates(t)
		}, func() lifecycleJourneyState { return clearanceCleared }},
		{"an independent checker executes the VAT suspension", func(t *testing.T) {
			t.Helper()
			j.executeSuspension(t)
		}, func() lifecycleJourneyState { return vatSuspended }},
		{"a maker proposes suspending the whole taxpayer", func(t *testing.T) {
			t.Helper()
			j.proposeParentSuspension(t)
		}, func() lifecycleJourneyState { return parentPending }},
		{"an independent checker approves the taxpayer suspension", func(t *testing.T) {
			t.Helper()
			j.approveParentSuspension(t)
		}, func() lifecycleJourneyState { return parentSuspended }},
		{"the suspension maker cannot propose reactivation", func(t *testing.T) {
			t.Helper()
			j.refuseSameMakerReactivation(t)
		}, func() lifecycleJourneyState { return parentSuspended }},
		{"reactivation without cure proof names both missing fields", func(t *testing.T) {
			t.Helper()
			j.refuseMissingCureProof(t)
		}, func() lifecycleJourneyState { return parentSuspended }},
		{"future-dated cure proof is refused naming the date", func(t *testing.T) {
			t.Helper()
			j.refuseFutureCureProof(t)
		}, func() lifecycleJourneyState { return parentSuspended }},
		{"a second maker proposes reactivation with cure proof", func(t *testing.T) {
			t.Helper()
			j.proposeReactivation(t)
		}, func() lifecycleJourneyState { return reactivationPending }},
		{"an independent checker approves reactivation", func(t *testing.T) {
			t.Helper()
			j.approveReactivation(t)
		}, func() lifecycleJourneyState { return reactivated }},
		{"only the still-eligible income tax permission is restored", func(t *testing.T) {
			t.Helper()
			j.assertRestoredPermissions(t)
		}, func() lifecycleJourneyState { return reactivated }},
	}
	runLifecycleSteps(t, steps, j.snapshot)
	j.assertFinalRows(t)
}

func lifecycleDormancyStatus(t *testing.T, a *app, tin, token string) lifecycleStatusView {
	t.Helper()
	resp := lifecycleRequest(t, a, "taxpayer status", http.MethodGet,
		"/api/v1/taxpayers/"+tin+"/status", token, nil)
	journeyStatus(t, "taxpayer status", resp, http.StatusOK)
	var view lifecycleStatusView
	journeyDecode(t, "taxpayer status", resp, &view)
	return view
}

func lifecycleAssertDormancyBoundary(t *testing.T, a *app, fx approvedTaxpayer, day0 time.Time) {
	t.Helper()
	status := lifecycleDormancyStatus(t, a, fx.TIN, testTokenApplicant1)
	if status.Status != "active" || status.Revision != 1 ||
		status.LastActivityDate != day0.Format(time.DateOnly) ||
		status.InactiveDays != 364 {
		t.Fatalf("364-day status view = %+v", status)
	}
	for _, read := range []struct {
		path  string
		token string
	}{
		{"/api/v1/profile", testTokenApplicant1},
		{"/api/v1/taxpayers/" + fx.TIN + "/status", testTokenApplicant1},
		{"/api/v1/taxpayers/" + fx.TIN + "/permissions?date=" + day0.Format(time.DateOnly), testTokenApplicant1},
		{"/api/v1/taxpayers/" + fx.TIN + "/membership?date=" + day0.Format(time.DateOnly), testTokenApplicant1},
		{"/api/v1/taxpayers/" + fx.TIN, testTokenCheckerA},
	} {
		journeyStatus(t, "read-only operation", lifecycleRequest(t, a, "read-only operation",
			http.MethodGet, read.path, read.token, nil), http.StatusOK)
	}
	result := lifecycleRequestDormancyRun(t, a)
	if result.Date != day0.AddDate(0, 0, 364).Format(time.DateOnly) ||
		result.DormantCount != 0 || len(result.Dormant) != 0 || result.SkippedActivity != 1 {
		t.Fatalf("364-day daily run = %+v", result)
	}
}

func lifecycleAssertDormancyApplied(t *testing.T, a *app, fx approvedTaxpayer, taxpayerRef string, day0 time.Time) {
	t.Helper()
	result := lifecycleRequestDormancyRun(t, a)
	dormantDay := day0.AddDate(0, 0, 365).Format(time.DateOnly)
	if result.Date != dormantDay || result.DormantCount != 1 || len(result.Dormant) != 1 {
		t.Fatalf("365-day daily run = %+v", result)
	}
	transition := result.Dormant[0]
	if transition.Taxpayer != taxpayerRef || transition.TIN != fx.TIN ||
		transition.PreviousState != "active" || transition.NextState != "dormant" ||
		transition.ActivityDate != day0.Format(time.DateOnly) ||
		transition.InactiveDays != 365 || transition.EffectiveDate != dormantDay ||
		transition.Revision != 2 {
		t.Fatalf("365-day dormancy transition = %+v", transition)
	}
	repeat := lifecycleRequestDormancyRun(t, a)
	if repeat.DormantCount != 0 || len(repeat.Dormant) != 0 || repeat.Date != dormantDay {
		t.Fatalf("repeated dormancy run = %+v", repeat)
	}
}

type dormancyJourney struct {
	a                      *app
	fx                     approvedTaxpayer
	taxpayerRef            string
	day0                   time.Time
	profile                map[string]any
	vatRef                 string
	parentRequestRef       string
	parentReactivationRef  string
	dormantReactivationRef string
}

func (j *dormancyJourney) dayText(offset int) string {
	return j.day0.AddDate(0, 0, offset).Format(time.DateOnly)
}

func (j *dormancyJourney) snapshot(t *testing.T) lifecycleJourneyState {
	t.Helper()
	return lifecycleSnapshot(t, j.a, j.taxpayerRef)
}

func (j *dormancyJourney) amendContact(t *testing.T) {
	t.Helper()
	j.a.clock.Set(j.day0.AddDate(0, 0, 10))
	lifecycleAmendContactEmail(t, j.a, testTokenApplicant1, testTokenCheckerA, j.fx.Party, j.profile)
}

func (j *dormancyJourney) activateVAT(t *testing.T) {
	t.Helper()
	j.a.clock.Set(j.day0.AddDate(0, 0, 20))
	vat := lifecycleRequestAndApproveType(t, j.a, j.fx.TIN, testTokenApplicant1, testTokenCheckerA,
		"vat", j.dayText(20))
	if vat.State != "active" || vat.EffectiveStart != j.dayText(20) {
		t.Fatalf("activated VAT = %+v", vat)
	}
	j.vatRef = vat.Reference
}

func (j *dormancyJourney) suspendVAT(t *testing.T) {
	t.Helper()
	j.a.clock.Set(j.day0.AddDate(0, 0, 21))
	j.a.syncFiling(t)
	lifecycleSuspendVATTypeThroughGates(t, j.a, j.fx.TIN, j.vatRef, j.dayText(21))
}

func (j *dormancyJourney) reactivateVAT(t *testing.T) {
	t.Helper()
	j.a.clock.Set(j.day0.AddDate(0, 0, 21).Add(time.Hour))
	resp := lifecycleRequest(t, j.a, "propose VAT reactivation", http.MethodPost,
		lifecycleTypeStatusRequestsPath(j.fx.TIN, j.vatRef), testTokenMakerA,
		lifecycleProposalBody(1, "active", "cure verified", "CURE-R9B", j.dayText(21)))
	journeyStatus(t, "propose VAT reactivation", resp, http.StatusOK)
	var proposal typeStatusProposalView
	journeyDecode(t, "propose VAT reactivation", resp, &proposal)
	if proposal.Reference == "" || proposal.PreviousState != "suspended" ||
		proposal.ProposedState != "active" || proposal.SupportingReference != "CURE-R9B" ||
		proposal.EventDate != j.dayText(21) {
		t.Fatalf("VAT reactivation proposal = %+v", proposal)
	}
	approveResp := lifecycleRequest(t, j.a, "approve VAT reactivation", http.MethodPost,
		lifecycleTypeStatusDecisionPath(j.fx.TIN, j.vatRef, proposal.Reference, "approve"), testTokenCheckerA,
		lifecycleDecisionBody(1, "cure verified"))
	journeyStatus(t, "approve VAT reactivation", approveResp, http.StatusOK)
	var registration typeRegistrationWithSuspension
	journeyDecode(t, "approve VAT reactivation", approveResp, &registration)
	if registration.State != "active" || registration.EffectiveDate != j.dayText(21) {
		t.Fatalf("reactivated VAT = %+v", registration)
	}
}

func (j *dormancyJourney) proposeParentSuspension(t *testing.T) {
	t.Helper()
	j.a.clock.Set(j.day0.AddDate(0, 0, 22))
	resp := lifecycleRequest(t, j.a, "propose dormancy-cycle parent suspension", http.MethodPost,
		lifecycleStatusRequestsPath(j.fx.TIN), testTokenMakerA,
		lifecycleProposalBody(1, "suspended", "review", "", ""))
	journeyStatus(t, "propose dormancy-cycle parent suspension", resp, http.StatusOK)
	var request closureRequestView
	journeyDecode(t, "propose dormancy-cycle parent suspension", resp, &request)
	j.parentRequestRef = request.Reference
	if request.Reference == "" || request.DecisionState != "pending" {
		t.Fatalf("dormancy-cycle parent proposal = %+v", request)
	}
}

func (j *dormancyJourney) approveParentSuspension(t *testing.T) {
	t.Helper()
	resp := lifecycleRequest(t, j.a, "approve dormancy-cycle parent suspension", http.MethodPost,
		lifecycleStatusDecisionPath(j.fx.TIN, j.parentRequestRef), testTokenCheckerA,
		lifecycleDecisionBody(1, "suspension verified"))
	journeyStatus(t, "approve dormancy-cycle parent suspension", resp, http.StatusOK)
}

func (j *dormancyJourney) proposeParentReactivation(t *testing.T) {
	t.Helper()
	j.a.clock.Set(j.day0.AddDate(0, 0, 22).Add(time.Hour))
	resp := lifecycleRequest(t, j.a, "propose dormancy-cycle parent reactivation", http.MethodPost,
		lifecycleStatusRequestsPath(j.fx.TIN), testTokenMakerA2,
		lifecycleProposalBody(1, "active", "review resolved", "CURE-PARENT", j.dayText(22)))
	journeyStatus(t, "propose dormancy-cycle parent reactivation", resp, http.StatusOK)
	var request closureRequestView
	journeyDecode(t, "propose dormancy-cycle parent reactivation", resp, &request)
	j.parentReactivationRef = request.Reference
	if request.PreviousState != "suspended" || request.ProposedState != "active" ||
		request.SupportingReference != "CURE-PARENT" {
		t.Fatalf("dormancy-cycle parent reactivation proposal = %+v", request)
	}
}

func (j *dormancyJourney) approveParentReactivation(t *testing.T) {
	t.Helper()
	resp := lifecycleRequest(t, j.a, "approve dormancy-cycle parent reactivation", http.MethodPost,
		lifecycleStatusDecisionPath(j.fx.TIN, j.parentReactivationRef), testTokenCheckerA,
		lifecycleDecisionBody(1, "cure verified"))
	journeyStatus(t, "approve dormancy-cycle parent reactivation", resp, http.StatusOK)
}

func (j *dormancyJourney) assertDormancyBoundary(t *testing.T) {
	t.Helper()
	j.a.clock.Set(j.day0.AddDate(0, 0, 386))
	lifecycleAssertDormancyBoundary(t, j.a, j.fx, j.day0.AddDate(0, 0, 22))
}

func (j *dormancyJourney) applyDormancy(t *testing.T) {
	t.Helper()
	j.a.clock.Set(j.day0.AddDate(0, 0, 387))
	lifecycleAssertDormancyApplied(t, j.a, j.fx, j.taxpayerRef, j.day0.AddDate(0, 0, 22))
}

func (j *dormancyJourney) assertDormantPermissions(t *testing.T) {
	t.Helper()
	resp := lifecycleRequest(t, j.a, "dormant permissions", http.MethodGet,
		"/api/v1/taxpayers/"+j.fx.TIN+"/effective-permissions?date="+j.dayText(387), testTokenApplicant1, nil)
	lifecycleAssertPermission(t, "dormant permissions", resp, lifecyclePermissionExpectation{
		parent: "dormant", restriction: "parent_dormant", typeName: "vat",
		typeState: "active", effective: "restricted", reason: "parent_dormant",
	})
	status := lifecycleDormancyStatus(t, j.a, j.fx.TIN, testTokenApplicant1)
	if status.Status != "dormant" || status.InactiveDays != 365 ||
		status.LastActivityDate != j.dayText(22) || len(status.Permissions) != 1 ||
		status.Permissions[0].Allowed || status.Permissions[0].Reason != "parent_dormant" {
		t.Fatalf("dormant status view = %+v", status)
	}
}

func (j *dormancyJourney) refuseMissingReturnProof(t *testing.T) {
	t.Helper()
	resp := lifecycleRequest(t, j.a, "dormant reactivation without proof", http.MethodPost,
		lifecycleStatusRequestsPath(j.fx.TIN), testTokenMakerA2,
		lifecycleProposalBody(2, "active", "back in business", "", ""))
	problem := journeyProblemBody(t, "dormant reactivation without proof", resp,
		http.StatusUnprocessableEntity)
	requireJourneyIssue(t, "dormant reactivation missing reference", problem,
		"/supporting_reference", "missing")
	requireJourneyIssue(t, "dormant reactivation missing event date", problem,
		"/event_date", "missing")
}

func (j *dormancyJourney) proposeReturnFromDormancy(t *testing.T) {
	t.Helper()
	resp := lifecycleRequest(t, j.a, "propose dormant reactivation", http.MethodPost,
		lifecycleStatusRequestsPath(j.fx.TIN), testTokenMakerA2,
		lifecycleProposalBody(2, "active", "back in business", "RETURN-1", j.dayText(387)))
	journeyStatus(t, "propose dormant reactivation", resp, http.StatusOK)
	var request closureRequestView
	journeyDecode(t, "propose dormant reactivation", resp, &request)
	j.dormantReactivationRef = request.Reference
	if request.Reference == "" || request.PreviousState != "dormant" ||
		request.ProposedState != "active" || request.DecisionState != "pending" ||
		request.Maker != "principal-maker-a2" || request.SupportingReference != "RETURN-1" ||
		request.EventDate != j.dayText(387) {
		t.Fatalf("dormant reactivation proposal = %+v", request)
	}
}

func (j *dormancyJourney) approveReturnFromDormancy(t *testing.T) {
	t.Helper()
	resp := lifecycleRequest(t, j.a, "approve dormant reactivation", http.MethodPost,
		lifecycleStatusDecisionPath(j.fx.TIN, j.dormantReactivationRef), testTokenCheckerA,
		lifecycleDecisionBody(2, "return verified"))
	journeyStatus(t, "approve dormant reactivation", resp, http.StatusOK)
	var view lifecycleStatusView
	journeyDecode(t, "approve dormant reactivation", resp, &view)
	if view.Status != "active" || view.Revision != 2 || view.Date != j.dayText(387) ||
		view.EffectiveDate != j.dayText(387) || view.LastActivityDate != j.dayText(387) ||
		view.InactiveDays != 0 || view.Request == nil ||
		view.Request.DecisionState != "approved" ||
		view.Request.DecidedBy != "principal-checker-a" ||
		view.Request.EffectiveDate != j.dayText(387) {
		t.Fatalf("returned from dormancy view = %+v", view)
	}
}

func (j *dormancyJourney) assertReturnedPermissions(t *testing.T) {
	t.Helper()
	resp := lifecycleRequest(t, j.a, "returned permissions", http.MethodGet,
		"/api/v1/taxpayers/"+j.fx.TIN+"/effective-permissions?date="+j.dayText(387), testTokenApplicant1, nil)
	lifecycleAssertPermission(t, "returned permissions", resp, lifecyclePermissionExpectation{
		parent: "active", typeName: "vat", typeState: "active", effective: "active",
		allowed: true,
	})
}

func (j *dormancyJourney) assertFinalRows(t *testing.T) {
	t.Helper()
	for _, tc := range []struct {
		label string
		query string
		want  int64
	}{
		{"dormancy history", `SELECT count(*) FROM history_record WHERE target = $1 AND action = 'taxpayer_dormant'`, 1},
		{"dormancy decision", `SELECT count(*) FROM taxpayer_status_decision WHERE target = $1 AND action = 'dormant'`, 1},
		{"parent reactivations", `SELECT count(*) FROM history_record WHERE target = $1 AND action = 'taxpayer_reactivated'`, 2},
		{"suspension cases", `SELECT count(*) FROM suspension_case c JOIN type_registration r ON r.reference = c.registration WHERE r.taxpayer = $1`, 1},
	} {
		requireJourneyEqual(t, tc.label, readJSONCount(t, j.a.store, tc.query, j.taxpayerRef), tc.want)
	}
	requireJourneyEqual(t, "activity rows", readJSONCount(t, j.a.store,
		`SELECT count(*) FROM taxpayer_activity WHERE taxpayer = $1`, j.taxpayerRef), int64(6))
}

// TestDormancyAndReturnJourneyThroughProductionRoutes follows J47 over the
// production router: registration, a contact amendment, VAT activation, a VAT
// suspension and cure, and a parent suspension and reactivation each record
// qualifying activity on the day they happen; read-only operations and a daily
// run 364 days later leave the taxpayer active; the 365th day marks it dormant
// once and a repeated run does not duplicate it; dormant permissions are
// restricted; a second maker proposes reactivation with proof and an
// independent checker approves the return, restoring eligible VAT permission.
func TestDormancyAndReturnJourneyThroughProductionRoutes(t *testing.T) {
	t.Parallel()
	a := startAppWithSteppedDelivery(t, newTestDatabase(t, "dormancyjourney").url)
	profile := validOrganisationProfile()
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{Kind: "organisation", Profile: profile})
	j := &dormancyJourney{
		a: a, fx: fx, profile: profile,
		taxpayerRef: readJSONString(t, a.store, `SELECT reference FROM taxpayer WHERE tin = $1`, fx.TIN),
		day0:        a.clock.Now().UTC(),
	}
	dayText := j.dayText
	base := lifecycleJourneyState{
		Taxpayer: "active:1",
		Activity: "registration:" + dayText(0),
	}
	amended := base
	amended.Activity = base.Activity + ",profile_change:" + dayText(10)
	activated := amended
	activated.Types = "vat=active:" + dayText(20) + ":"
	activated.Activity = amended.Activity + ",type_activation:" + dayText(20)
	typeSuspended := activated
	typeSuspended.TypeRequests = "approved:suspended:principal-maker-a:principal-checker-a"
	typeSuspended.Cases = "vat=executed"
	typeSuspended.Types = "vat=suspended:" + dayText(20) + ":"
	typeReactivated := typeSuspended
	typeReactivated.TypeRequests = "approved:suspended:principal-maker-a:principal-checker-a," +
		"approved:active:principal-maker-a:principal-checker-a"
	typeReactivated.Types = "vat=active:" + dayText(20) + ":"
	typeReactivated.Activity = typeSuspended.Activity + ",type_reactivation:" + dayText(21)
	parentPending := typeReactivated
	parentPending.Requests = "pending:suspended:principal-maker-a::"
	parentPending.History = "taxpayer_status_proposed"
	parentPending.Decisions = "status_proposed@principal-maker-a"
	parentSuspended := parentPending
	parentSuspended.Taxpayer = "suspended:1"
	parentSuspended.Requests = "approved:suspended:principal-maker-a:principal-checker-a:" + dayText(22)
	parentSuspended.History = "taxpayer_status_proposed,taxpayer_suspended"
	parentSuspended.Decisions = "status_proposed@principal-maker-a,suspended@principal-checker-a"
	parentReactivationPending := parentSuspended
	parentReactivationPending.Requests = parentSuspended.Requests +
		",pending:active:principal-maker-a2::"
	parentReactivationPending.History = "taxpayer_status_proposed,taxpayer_suspended,taxpayer_status_proposed"
	parentReactivationPending.Decisions = "status_proposed@principal-maker-a,suspended@principal-checker-a," +
		"status_proposed@principal-maker-a2"
	returned := parentReactivationPending
	returned.Taxpayer = "active:1"
	returned.Requests = parentSuspended.Requests +
		",approved:active:principal-maker-a2:principal-checker-a:" + dayText(22)
	returned.History = "taxpayer_status_proposed,taxpayer_suspended,taxpayer_status_proposed,taxpayer_reactivated"
	returned.Decisions = "status_proposed@principal-maker-a,suspended@principal-checker-a," +
		"status_proposed@principal-maker-a2,reactivated@principal-checker-a"
	returned.Activity = typeReactivated.Activity + ",taxpayer_reactivation:" + dayText(22)
	dormantApplied := returned
	dormantApplied.Taxpayer = "dormant:2"
	dormantApplied.History = returned.History + ",taxpayer_dormant"
	dormantApplied.Decisions = returned.Decisions + ",dormant@principal-service"
	dormantPending := dormantApplied
	dormantPending.Requests = dormantApplied.Requests + ",pending:active:principal-maker-a2::"
	dormantPending.History = dormantApplied.History + ",taxpayer_status_proposed"
	dormantPending.Decisions = dormantApplied.Decisions + ",status_proposed@principal-maker-a2"
	returnedFromDormancy := dormantPending
	returnedFromDormancy.Taxpayer = "active:2"
	returnedFromDormancy.Requests = dormantApplied.Requests +
		",approved:active:principal-maker-a2:principal-checker-a:" + dayText(387)
	returnedFromDormancy.History = dormantPending.History + ",taxpayer_reactivated"
	returnedFromDormancy.Decisions = dormantPending.Decisions + ",reactivated@principal-checker-a"
	returnedFromDormancy.Activity = dormantApplied.Activity + ",taxpayer_reactivation:" + dayText(387)

	steps := []lifecycleStep{
		{"the owner amends the contact email on day 10", func(t *testing.T) {
			t.Helper()
			j.amendContact(t)
		}, func() lifecycleJourneyState { return amended }},
		{"VAT becomes active on day 20", func(t *testing.T) {
			t.Helper()
			j.activateVAT(t)
		}, func() lifecycleJourneyState { return activated }},
		{"VAT is suspended through clearance on day 21", func(t *testing.T) {
			t.Helper()
			j.suspendVAT(t)
		}, func() lifecycleJourneyState { return typeSuspended }},
		{"VAT is reactivated with cure proof on day 21", func(t *testing.T) {
			t.Helper()
			j.reactivateVAT(t)
		}, func() lifecycleJourneyState { return typeReactivated }},
		{"a maker proposes suspending the whole taxpayer on day 22", func(t *testing.T) {
			t.Helper()
			j.proposeParentSuspension(t)
		}, func() lifecycleJourneyState { return parentPending }},
		{"an independent checker suspends the taxpayer on day 22", func(t *testing.T) {
			t.Helper()
			j.approveParentSuspension(t)
		}, func() lifecycleJourneyState { return parentSuspended }},
		{"a second maker proposes parent reactivation on day 22", func(t *testing.T) {
			t.Helper()
			j.proposeParentReactivation(t)
		}, func() lifecycleJourneyState { return parentReactivationPending }},
		{"an independent checker returns the taxpayer to active on day 22", func(t *testing.T) {
			t.Helper()
			j.approveParentReactivation(t)
		}, func() lifecycleJourneyState { return returned }},
		{"read-only reads and the 364-day daily run leave activity age unchanged", func(t *testing.T) {
			t.Helper()
			j.assertDormancyBoundary(t)
		}, func() lifecycleJourneyState { return returned }},
		{"the 365-day daily run marks the taxpayer dormant once", func(t *testing.T) {
			t.Helper()
			j.applyDormancy(t)
		}, func() lifecycleJourneyState { return dormantApplied }},
		{"dormant effective permissions are restricted", func(t *testing.T) {
			t.Helper()
			j.assertDormantPermissions(t)
		}, func() lifecycleJourneyState { return dormantApplied }},
		{"dormant reactivation without proof names both missing fields", func(t *testing.T) {
			t.Helper()
			j.refuseMissingReturnProof(t)
		}, func() lifecycleJourneyState { return dormantApplied }},
		{"a second maker proposes return from dormancy with proof", func(t *testing.T) {
			t.Helper()
			j.proposeReturnFromDormancy(t)
		}, func() lifecycleJourneyState { return dormantPending }},
		{"an independent checker approves the return from dormancy", func(t *testing.T) {
			t.Helper()
			j.approveReturnFromDormancy(t)
		}, func() lifecycleJourneyState { return returnedFromDormancy }},
		{"eligible permissions return after dormancy", func(t *testing.T) {
			t.Helper()
			j.assertReturnedPermissions(t)
		}, func() lifecycleJourneyState { return returnedFromDormancy }},
	}
	runLifecycleSteps(t, steps, j.snapshot)
	j.assertFinalRows(t)
}
