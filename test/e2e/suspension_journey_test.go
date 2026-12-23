package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/registration"
)

// journeyTaxType is the type registration response shape a maintenance screen
// reads after requesting, approving or reinstating one tax type.
type journeyTaxType struct {
	Reference      string                     `json:"reference"`
	Taxpayer       string                     `json:"taxpayer"`
	Type           string                     `json:"type"`
	State          string                     `json:"state"`
	Revision       int                        `json:"revision"`
	FIN            string                     `json:"fin"`
	EffectiveStart string                     `json:"effective_start"`
	EffectiveEnd   string                     `json:"effective_end"`
	EffectiveDate  string                     `json:"effective_date"`
	StatusRequests []journeyTypeStatusRequest `json:"status_requests"`
	Suspension     *journeyClearanceView      `json:"suspension"`
}

type journeyTypeStatusRequest struct {
	Reference           string `json:"reference"`
	Registration        string `json:"registration"`
	TargetRevision      int    `json:"target_revision"`
	PreviousState       string `json:"previous_state"`
	ProposedState       string `json:"proposed_state"`
	Reason              string `json:"reason"`
	SupportingReference string `json:"supporting_reference"`
	EventDate           string `json:"event_date"`
	Owner               string `json:"owner"`
	Maker               string `json:"maker"`
	DecisionState       string `json:"decision_state"`
	DecidedBy           string `json:"decided_by"`
	DecisionReason      string `json:"decision_reason"`
	EffectiveDate       string `json:"effective_date"`
}

type journeyClearanceView struct {
	Status              string   `json:"status"`
	CaseReference       string   `json:"case_reference"`
	CaseState           string   `json:"case_state"`
	GatesPassed         []string `json:"gates_passed"`
	GatesOutstanding    []string `json:"gates_outstanding"`
	SuspensionPermitted bool     `json:"suspension_permitted"`
}

type journeySuspensionCase struct {
	Reference    string                   `json:"reference"`
	Registration string                   `json:"registration"`
	Taxpayer     string                   `json:"taxpayer"`
	TaxType      string                   `json:"tax_type"`
	State        string                   `json:"state"`
	Revision     int                      `json:"revision"`
	Supervisor   string                   `json:"supervisor"`
	Reason       string                   `json:"reason"`
	StartDate    string                   `json:"start_date"`
	FinalChecker string                   `json:"final_checker"`
	ExecutedAt   string                   `json:"executed_at"`
	Checks       []journeySuspensionCheck `json:"checks"`
}

type journeySuspensionCheck struct {
	Kind        string         `json:"kind"`
	Outcome     string         `json:"outcome"`
	Detail      map[string]any `json:"detail"`
	EvaluatedAt string         `json:"evaluated_at"`
}

type journeySuspensionCaseCheck struct {
	Reference           string                   `json:"reference"`
	Registration        string                   `json:"registration"`
	TaxType             string                   `json:"tax_type"`
	State               string                   `json:"state"`
	Revision            int                      `json:"revision"`
	StartDate           string                   `json:"start_date"`
	Gates               []journeySuspensionCheck `json:"gates"`
	GatesPassed         []string                 `json:"gates_passed"`
	GatesOutstanding    []string                 `json:"gates_outstanding"`
	SuspensionPermitted bool                     `json:"suspension_permitted"`
}

type journeyPublicValidity struct {
	Valid           bool   `json:"valid"`
	Status          string `json:"status"`
	Name            string `json:"name"`
	EffectiveDate   string `json:"effective_date"`
	CessationDate   string `json:"cessation_date"`
	AnswerTime      string `json:"answer_time"`
	ConsultationRef string `json:"consultation_reference"`
}

type journeyBalanceSnapshot struct {
	Registration    string `json:"registration"`
	TaxType         string `json:"tax_type"`
	Currency        string `json:"currency"`
	Cutoff          string `json:"cutoff"`
	SourceRevision  string `json:"source_revision"`
	Debit           string `json:"debit"`
	Credit          string `json:"credit"`
	ReservedCredit  string `json:"reserved_credit"`
	AvailableCredit string `json:"available_credit"`
	Amount          string `json:"amount"`
	Kind            string `json:"kind"`
	ReceivedAt      string `json:"received_at"`
}

// suspensionJourneyState is the durable state checked after every step.
type suspensionJourneyState struct {
	TaxpayerStatus          string
	VATState                string
	VATEffectiveStart       string
	VATEffectiveDate        string
	IncomeState             string
	Membership              string
	StatusRequests          string
	BalanceSnapshots        int64
	BalanceRows             string
	CaseCount               int64
	CaseState               string
	CaseRevision            int64
	CaseSupervisor          string
	CaseReason              string
	CaseFinalChecker        string
	CaseExecutedAt          string
	Gates                   string
	CaseHistory             string
	StatusProposedHistory   int64
	CaseOpenedHistory       int64
	SuspensionHistory       int64
	ReactivationHistory     int64
	SuspensionNotices       int64
	FilingPauses            int64
	FilingResumptions       int64
	CertificateReplacements int64
}

func activateSuspensionJourneyType(t *testing.T, a *app, fx approvedTaxpayer, taxType string, voluntary bool) journeyTaxType {
	t.Helper()
	today := a.clock.Now().UTC().Format(time.DateOnly)
	selection := map[string]any{"type": taxType, "requested_start": today}
	if voluntary {
		selection["voluntary"] = true
	}
	step := "request " + taxType
	requested := journeyCall(t, a, step, http.MethodPost, "/api/v1/taxpayers/"+fx.TIN+"/tax-types",
		testTokenApplicant1, journeyBody(t, step, map[string]any{"selections": []any{selection}}))
	journeyStatus(t, step, requested, http.StatusOK)
	var batch struct {
		TIN           string           `json:"tin"`
		Registrations []journeyTaxType `json:"registrations"`
	}
	journeyDecode(t, step, requested, &batch)
	if batch.TIN != fx.TIN || len(batch.Registrations) != 1 {
		t.Fatalf("%s batch = %+v, want one pending %s registration for %s", step, batch, taxType, fx.TIN)
	}
	pending := batch.Registrations[0]
	if pending.Reference == "" || pending.Type != taxType || pending.State != "pending" {
		t.Fatalf("%s pending registration = %+v", step, pending)
	}

	step = "approve " + taxType
	approved := journeyCall(t, a, step, http.MethodPost,
		"/api/v1/taxpayers/"+fx.TIN+"/tax-types/"+pending.Reference+"/approve",
		testTokenCheckerA, mustApprove(1))
	journeyStatus(t, step, approved, http.StatusOK)
	var reg journeyTaxType
	journeyDecode(t, step, approved, &reg)
	if reg.Reference != pending.Reference || reg.Taxpayer == "" || reg.Type != taxType ||
		reg.State != "active" || reg.EffectiveStart != today || reg.EffectiveDate != "" {
		t.Fatalf("%s registration = %+v, want active %s from %s", step, reg, taxType, today)
	}
	if taxType == "vat" && reg.FIN == "" {
		t.Fatalf("%s registration = %+v, want a VAT account number for the public check", step, reg)
	}
	return reg
}

func journeyMembershipStates(t *testing.T, a *app, tin, day string) string {
	t.Helper()
	path := "/api/v1/taxpayers/" + tin + "/membership?date=" + url.QueryEscape(day)
	resp := journeyCall(t, a, "dated membership", http.MethodGet, path, testTokenApplicant1, "")
	journeyStatus(t, "dated membership", resp, http.StatusOK)
	var regs []journeyTaxType
	journeyDecode(t, "dated membership", resp, &regs)
	states := map[string]string{}
	for _, reg := range regs {
		states[reg.Type] = reg.State
	}
	return fmt.Sprintf("vat=%s,income_tax=%s", states["vat"], states["income_tax"])
}

func journeyReadPublicValidity(t *testing.T, a *app, step, number string) journeyPublicValidity {
	t.Helper()
	resp := journeyCall(t, a, step, http.MethodGet,
		"/api/v1/public/validity?number="+url.QueryEscape(number), "", "")
	journeyStatus(t, step, resp, http.StatusOK)
	var out journeyPublicValidity
	journeyDecode(t, step, resp, &out)
	return out
}

func journeyRequireProblemIssue(t *testing.T, step string, resp httpResult, wantStatus int,
	pointer, reason string,
) api.Problem {
	t.Helper()
	journeyProblem(t, step, resp, wantStatus)
	var problem api.Problem
	if err := json.Unmarshal(resp.Body, &problem); err != nil {
		t.Fatalf("%s: decode problem %q: %v", step, string(resp.Body), err)
	}
	for _, issue := range problem.Errors {
		if issue.Pointer == pointer && issue.Reason == reason {
			return problem
		}
	}
	t.Fatalf("%s: problem errors = %+v, want pointer %q reason %q", step, problem.Errors, pointer, reason)
	return api.Problem{}
}

func journeyRequireClearanceBlocked(t *testing.T, step string, resp httpResult, wantDetails []string) {
	t.Helper()
	problem := journeyRequireProblemIssue(t, step, resp, http.StatusConflict, "/clearance", "clearance_blocked")
	details := make([]string, 0, len(problem.Errors))
	for _, issue := range problem.Errors {
		if issue.Pointer == "/clearance" && issue.Reason == "clearance_blocked" {
			details = append(details, issue.Detail)
		}
	}
	if !slices.Equal(details, wantDetails) {
		t.Fatalf("%s: blocked details = %v, want %v; body=%s", step, details, wantDetails, string(resp.Body))
	}
}

type suspensionJourney struct {
	t                *testing.T
	app              *app
	fx               approvedTaxpayer
	taxpayerRef      string
	today            string
	vat              journeyTaxType
	income           journeyTaxType
	vatRef           string
	caseRef          string
	suspendReqRef    string
	reactivateReqRef string
}

func (j *suspensionJourney) snapshot() suspensionJourneyState {
	t := j.t
	t.Helper()
	s := suspensionJourneyState{
		TaxpayerStatus:    readJSONString(t, j.app.store, `SELECT status FROM taxpayer WHERE tin = $1`, j.fx.TIN),
		VATState:          readJSONString(t, j.app.store, `SELECT state FROM type_registration WHERE reference = $1`, j.vatRef),
		VATEffectiveStart: readJSONString(t, j.app.store, `SELECT COALESCE(to_char(effective_start, 'YYYY-MM-DD'), '') FROM type_registration WHERE reference = $1`, j.vatRef),
		VATEffectiveDate:  readJSONString(t, j.app.store, `SELECT COALESCE((SELECT to_char(decided_at AT TIME ZONE 'UTC', 'YYYY-MM-DD') FROM type_registration_status_request WHERE registration = $1 AND proposed_state = 'active' AND decision_state = 'approved' ORDER BY decided_at DESC, reference DESC LIMIT 1), '')`, j.vatRef),
		IncomeState:       readJSONString(t, j.app.store, `SELECT state FROM type_registration WHERE reference = $1`, j.income.Reference),
		Membership:        journeyMembershipStates(t, j.app, j.fx.TIN, j.today),
		StatusRequests:    readJSONString(t, j.app.store, `SELECT COALESCE(string_agg(proposed_state || ':' || decision_state, ',' ORDER BY proposed_state, decision_state), '') FROM type_registration_status_request WHERE registration = $1`, j.vatRef),
		BalanceSnapshots:  readJSONCount(t, j.app.store, `SELECT count(*) FROM registration_balance_snapshot WHERE registration = $1`, j.vatRef),
		BalanceRows:       readJSONString(t, j.app.store, `SELECT COALESCE(string_agg(source_revision || ':' || debit_minor || ':' || credit_minor || ':' || reserved_credit_minor, ',' ORDER BY id), '') FROM registration_balance_snapshot WHERE registration = $1`, j.vatRef),
		CaseCount:         readJSONCount(t, j.app.store, `SELECT count(*) FROM suspension_case`),
		CaseState:         readJSONString(t, j.app.store, `SELECT COALESCE((SELECT state FROM suspension_case LIMIT 1), '')`),
		CaseRevision:      readJSONCount(t, j.app.store, `SELECT COALESCE(max(revision), 0) FROM suspension_case`),
		CaseSupervisor:    readJSONString(t, j.app.store, `SELECT COALESCE((SELECT supervisor FROM suspension_case LIMIT 1), '')`),
		CaseReason:        readJSONString(t, j.app.store, `SELECT COALESCE((SELECT reason FROM suspension_case LIMIT 1), '')`),
		CaseFinalChecker:  readJSONString(t, j.app.store, `SELECT COALESCE((SELECT final_checker FROM suspension_case LIMIT 1), '')`),
		CaseExecutedAt:    readJSONString(t, j.app.store, `SELECT COALESCE((SELECT to_char(executed_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"') FROM suspension_case LIMIT 1), '')`),
		Gates:             readJSONString(t, j.app.store, `SELECT COALESCE(string_agg(check_kind || ':' || outcome, ',' ORDER BY CASE check_kind WHEN 'open_cases' THEN 1 WHEN 'unposted_returns' THEN 2 WHEN 'balances' THEN 3 ELSE 4 END), '') FROM suspension_check WHERE case_ref = $1`, j.caseRef),
		CaseHistory:       readJSONString(t, j.app.store, `SELECT COALESCE(string_agg(action, ',' ORDER BY id), '') FROM history_record WHERE target = $1`, j.caseRef),
		StatusProposedHistory: readJSONCount(t, j.app.store,
			`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`, j.vatRef, registration.ActionTypeStatusProposed),
		CaseOpenedHistory: readJSONCount(t, j.app.store,
			`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`, j.vatRef, registration.ActionSuspensionCaseOpened),
		SuspensionHistory: readJSONCount(t, j.app.store,
			`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`, j.vatRef, registration.ActionTypeRegistrationSuspended),
		ReactivationHistory: readJSONCount(t, j.app.store,
			`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`, j.vatRef, registration.ActionTypeRegistrationReactivated),
		SuspensionNotices: readJSONCount(t, j.app.store,
			`SELECT count(*) FROM domain_events_outbox WHERE event_type = $1`, outbox.EventType(outbox.ActionSuspensionExecuted)),
		FilingPauses: readJSONCount(t, j.app.store,
			`SELECT count(*) FROM filing_instruction WHERE registration = $1 AND instruction = 'pause'`, j.vatRef),
		FilingResumptions: readJSONCount(t, j.app.store,
			`SELECT count(*) FROM domain_events_outbox WHERE event_type = $1`, outbox.EventType(outbox.ActionFilingResumption)),
		CertificateReplacements: readJSONCount(t, j.app.store,
			`SELECT count(*) FROM domain_events_outbox WHERE event_type = $1`, outbox.EventType(outbox.ActionCertificateReplacement)),
	}
	return s
}

type suspensionExpected struct {
	active, suspendedRequest, openedCase, oneGate, twoGates, withBalance, clearedCase, suspended, reinstatementRequested, reinstated suspensionJourneyState
}

func suspensionExpectedStates(today string) suspensionExpected {
	active := suspensionJourneyState{
		TaxpayerStatus:    "active",
		VATState:          "active",
		VATEffectiveStart: today,
		IncomeState:       "active",
		Membership:        "vat=active,income_tax=active",
	}
	suspendedRequest := active
	suspendedRequest.StatusRequests = "suspended:pending"
	suspendedRequest.StatusProposedHistory = 1
	openedCase := suspendedRequest
	openedCase.StatusRequests = "suspended:approved"
	openedCase.CaseCount = 1
	openedCase.CaseState = "opened"
	openedCase.CaseRevision = 1
	openedCase.CaseSupervisor = "principal-checker-a"
	openedCase.CaseReason = "temporary seasonal halt"
	openedCase.CaseHistory = "clearance_opened"
	openedCase.CaseOpenedHistory = 1
	oneGate := openedCase
	oneGate.CaseState = "checks_recorded"
	oneGate.CaseRevision = 2
	oneGate.Gates = "open_cases:passed"
	oneGate.CaseHistory = "clearance_opened,clearance_checks_recorded"
	twoGates := oneGate
	twoGates.Gates = "open_cases:passed,unposted_returns:passed"
	withBalance := twoGates
	withBalance.BalanceSnapshots = 1
	withBalance.BalanceRows = "acct-suspension-journey-1:0:0:0"
	clearedCase := withBalance
	clearedCase.CaseState = "cleared"
	clearedCase.CaseRevision = 3
	clearedCase.Gates = "open_cases:passed,unposted_returns:passed,balances:passed"
	clearedCase.CaseHistory = "clearance_opened,clearance_checks_recorded,clearance_cleared"
	suspended := clearedCase
	suspended.VATState = "suspended"
	suspended.Membership = "vat=suspended,income_tax=active"
	suspended.CaseState = "executed"
	suspended.CaseRevision = 4
	suspended.CaseFinalChecker = "principal-checker-a2"
	suspended.CaseExecutedAt = "2026-12-15T12:00:00Z"
	suspended.CaseHistory = "clearance_opened,clearance_checks_recorded,clearance_cleared,clearance_executed"
	suspended.SuspensionHistory = 1
	suspended.SuspensionNotices = 1
	suspended.FilingPauses = 1
	reinstatementRequested := suspended
	reinstatementRequested.StatusProposedHistory = 2
	reinstatementRequested.StatusRequests = "active:pending,suspended:approved"
	reinstated := reinstatementRequested
	reinstated.VATState = "active"
	reinstated.VATEffectiveDate = today
	reinstated.Membership = "vat=active,income_tax=active"
	reinstated.StatusRequests = "active:approved,suspended:approved"
	reinstated.ReactivationHistory = 1
	reinstated.FilingResumptions = 1
	reinstated.CertificateReplacements = 1

	return suspensionExpected{
		active:                 active,
		suspendedRequest:       suspendedRequest,
		openedCase:             openedCase,
		oneGate:                oneGate,
		twoGates:               twoGates,
		withBalance:            withBalance,
		clearedCase:            clearedCase,
		suspended:              suspended,
		reinstatementRequested: reinstatementRequested,
		reinstated:             reinstated,
	}
}

func (j *suspensionJourney) stepInitial() {
	t := j.t
	listed := journeyCall(t, j.app, "list tax types", http.MethodGet,
		"/api/v1/taxpayers/"+j.fx.TIN+"/tax-types", testTokenApplicant1, "")
	journeyStatus(t, "list tax types", listed, http.StatusOK)
	var regs []journeyTaxType
	journeyDecode(t, "list tax types", listed, &regs)
	states := map[string]journeyTaxType{}
	for _, reg := range regs {
		states[reg.Type] = reg
	}
	if states["vat"].Reference != j.vatRef || states["vat"].State != "active" ||
		states["income_tax"].Reference != j.income.Reference || states["income_tax"].State != "active" {
		t.Fatalf("listed tax types = %+v, want active VAT and income tax", regs)
	}
	if got := journeyMembershipStates(t, j.app, j.fx.TIN, j.today); got != "vat=active,income_tax=active" {
		t.Fatalf("dated membership = %q, want both active", got)
	}
	public := journeyReadPublicValidity(t, j.app, "public VAT validity", j.vat.FIN)
	if !public.Valid || public.Status != "active" || public.Name != "" ||
		public.EffectiveDate != j.today || public.AnswerTime == "" || public.ConsultationRef == "" {
		t.Fatalf("public VAT validity = %+v, want active VAT with consultation", public)
	}
	tinPublic := journeyReadPublicValidity(t, j.app, "public TIN validity", j.fx.TIN)
	if !tinPublic.Valid || tinPublic.Status != "active" {
		t.Fatalf("public TIN validity = %+v, want active taxpayer", tinPublic)
	}
}

func (j *suspensionJourney) stepRefuseInvalidSuspensions() {
	t := j.t
	before := j.snapshot()
	path := "/api/v1/taxpayers/" + j.fx.TIN + "/tax-types/" + j.vatRef + "/status-requests"
	for _, tc := range []struct {
		name    string
		body    map[string]any
		pointer string
		reason  string
	}{
		{name: "missing reason", body: map[string]any{
			"revision": 1, "proposed_state": "suspended", "event_date": j.today,
		}, pointer: "/reason", reason: "missing"},
		{name: "blank reason", body: map[string]any{
			"revision": 1, "proposed_state": "suspended", "reason": "   ", "event_date": j.today,
		}, pointer: "/reason", reason: "blank"},
		{name: "malformed event date", body: map[string]any{
			"revision": 1, "proposed_state": "suspended", "reason": "temporary halt", "event_date": "2026-12-32",
		}, pointer: "/event_date", reason: "invalid_format"},
		{name: "past suspension start", body: map[string]any{
			"revision": 1, "proposed_state": "suspended", "reason": "temporary halt", "event_date": "2026-12-14",
		}, pointer: "/event_date", reason: "past_date"},
	} {
		rec := journeyCall(t, j.app, tc.name, http.MethodPost, path, testTokenApplicant1,
			journeyBody(t, tc.name, tc.body))
		journeyRequireProblemIssue(t, tc.name, rec, http.StatusUnprocessableEntity, tc.pointer, tc.reason)
		if got := j.snapshot(); got != before {
			t.Fatalf("%s changed state: %+v, want %+v", tc.name, got, before)
		}
	}
}

func (j *suspensionJourney) stepRequestSuspension() {
	t := j.t
	rec := journeyCall(t, j.app, "request suspension", http.MethodPost,
		"/api/v1/taxpayers/"+j.fx.TIN+"/tax-types/"+j.vatRef+"/status-requests", testTokenApplicant1,
		journeyBody(t, "request suspension", map[string]any{
			"revision": 1, "proposed_state": "suspended",
			"reason": "temporary seasonal halt", "event_date": j.today,
		}))
	journeyStatus(t, "request suspension", rec, http.StatusOK)
	var request journeyTypeStatusRequest
	journeyDecode(t, "request suspension", rec, &request)
	if request.Reference == "" || request.Registration != j.vatRef ||
		request.TargetRevision != j.vat.Revision || request.PreviousState != "active" ||
		request.ProposedState != "suspended" || request.Reason != "temporary seasonal halt" ||
		request.EventDate != j.today || request.Owner != "principal-applicant-1" ||
		request.Maker != "principal-applicant-1" || request.DecisionState != "pending" ||
		request.DecidedBy != "" || request.DecisionReason != "" {
		t.Fatalf("suspension request = %+v", request)
	}
	j.suspendReqRef = request.Reference
}

func (j *suspensionJourney) stepOpenClearanceCase() {
	t := j.t
	rec := journeyCall(t, j.app, "open clearance case", http.MethodPost,
		"/api/v1/taxpayers/"+j.fx.TIN+"/tax-types/"+j.vatRef+"/status-requests/"+j.suspendReqRef+"/approve",
		testTokenCheckerA, journeyBody(t, "open clearance case", map[string]any{
			"revision": 1, "reason": "clearance opened",
		}))
	journeyStatus(t, "open clearance case", rec, http.StatusOK)
	var reg journeyTaxType
	journeyDecode(t, "open clearance case", rec, &reg)
	if reg.Reference != j.vatRef || reg.State != "active" || reg.Suspension == nil {
		t.Fatalf("approved suspension before clearance = %+v, want active VAT with clearance view", reg)
	}
	view := reg.Suspension
	if view.Status != "pending_case" || view.CaseReference == "" || view.CaseState != "opened" ||
		len(view.GatesPassed) != 0 ||
		!slices.Equal(view.GatesOutstanding, []string{"open_cases", "unposted_returns", "balances"}) ||
		view.SuspensionPermitted {
		t.Fatalf("clearance view = %+v", view)
	}
	j.caseRef = view.CaseReference

	checkRec := journeyCall(t, j.app, "read opened case", http.MethodGet,
		"/api/v1/suspension-cases/"+j.caseRef, "checker-a2", "")
	journeyStatus(t, "read opened case", checkRec, http.StatusOK)
	var check journeySuspensionCaseCheck
	journeyDecode(t, "read opened case", checkRec, &check)
	if check.Reference != j.caseRef || check.Registration != j.vatRef || check.TaxType != "vat" ||
		check.State != "opened" || check.Revision != 1 || check.StartDate != j.today ||
		len(check.Gates) != 3 || len(check.GatesPassed) != 0 ||
		!slices.Equal(check.GatesOutstanding, []string{"open_cases", "unposted_returns", "balances"}) ||
		check.SuspensionPermitted {
		t.Fatalf("opened case check = %+v", check)
	}
	for _, gate := range check.Gates {
		if gate.Outcome != "pending" {
			t.Fatalf("opened gate = %+v, want pending", gate)
		}
	}
}

func (j *suspensionJourney) stepRefusePrematureFinal() {
	t := j.t
	before := j.snapshot()
	rec := journeyCall(t, j.app, "premature final approval", http.MethodPost,
		"/api/v1/suspension-cases/"+j.caseRef+"/approve", "checker-a2",
		journeyBody(t, "premature final approval", map[string]any{"reason": "premature approval"}))
	journeyRequireClearanceBlocked(t, "premature final approval", rec,
		[]string{"balances:pending", "open_cases:pending", "unposted_returns:pending"})
	if got := j.snapshot(); got != before {
		t.Fatalf("premature final approval changed state: %+v, want %+v", got, before)
	}
}

func (j *suspensionJourney) stepOpenCasesGate() {
	t := j.t
	path := "/api/v1/suspension-cases/" + j.caseRef + "/checks/open_cases"
	body := journeyBody(t, "open-cases gate", map[string]any{"outcome": "passed"})
	rec := journeyCall(t, j.app, "open-cases gate", http.MethodPost, path, "checker-a2", body)
	journeyStatus(t, "open-cases gate", rec, http.StatusOK)
	var c journeySuspensionCase
	journeyDecode(t, "open-cases gate", rec, &c)
	if c.Reference != j.caseRef || c.Registration != j.vatRef || c.Taxpayer != j.taxpayerRef ||
		c.TaxType != "vat" || c.State != "checks_recorded" || c.Revision != 2 ||
		c.Supervisor != "principal-checker-a" || len(c.Checks) != 1 ||
		c.Checks[0].Kind != "open_cases" || c.Checks[0].Outcome != "passed" ||
		c.Checks[0].EvaluatedAt == "" {
		t.Fatalf("after open-cases gate = %+v", c)
	}
	afterFirst := j.snapshot()
	repeat := journeyCall(t, j.app, "repeat open-cases gate", http.MethodPost, path, "checker-a2", body)
	journeyStatus(t, "repeat open-cases gate", repeat, http.StatusOK)
	var again journeySuspensionCase
	journeyDecode(t, "repeat open-cases gate", repeat, &again)
	if again.State != c.State || again.Revision != c.Revision || len(again.Checks) != 1 ||
		again.Checks[0].Kind != "open_cases" || again.Checks[0].Outcome != "passed" {
		t.Fatalf("repeated open-cases gate = %+v, want unchanged %+v", again, c)
	}
	if got := j.snapshot(); got != afterFirst {
		t.Fatalf("repeating open-cases gate changed state: %+v, want %+v", got, afterFirst)
	}
}

func (j *suspensionJourney) stepUnpostedReturnsGate() {
	t := j.t
	rec := journeyCall(t, j.app, "unposted-returns gate", http.MethodPost,
		"/api/v1/suspension-cases/"+j.caseRef+"/checks/unposted_returns", "checker-a2",
		journeyBody(t, "unposted-returns gate", map[string]any{"outcome": "passed"}))
	journeyStatus(t, "unposted-returns gate", rec, http.StatusOK)
	var c journeySuspensionCase
	journeyDecode(t, "unposted-returns gate", rec, &c)
	if c.State != "checks_recorded" || c.Revision != 2 || len(c.Checks) != 2 ||
		c.Checks[0].Kind != "open_cases" || c.Checks[0].Outcome != "passed" ||
		c.Checks[1].Kind != "unposted_returns" || c.Checks[1].Outcome != "passed" {
		t.Fatalf("after unposted-returns gate = %+v", c)
	}
}

func (j *suspensionJourney) stepPostBalanceSnapshot() {
	t := j.t
	cutoff := j.app.clock.Now().UTC().Format(time.RFC3339Nano)
	rec := journeyCall(t, j.app, "post balance snapshot", http.MethodPost,
		"/api/v1/registrations/"+j.vatRef+"/balance-snapshots", testTokenService,
		journeyBody(t, "post balance snapshot", map[string]any{
			"currency": "example", "cutoff": cutoff,
			"source_revision": "acct-suspension-journey-1",
			"debit":           "0.00", "credit": "0.00", "reserved_credit": "0.00",
		}))
	journeyStatus(t, "post balance snapshot", rec, http.StatusOK)
	var balance journeyBalanceSnapshot
	journeyDecode(t, "post balance snapshot", rec, &balance)
	if balance.Registration != j.vatRef || balance.TaxType != "vat" || balance.Currency != "example" ||
		balance.Cutoff != cutoff || balance.SourceRevision != "acct-suspension-journey-1" ||
		balance.Debit != "0.00" || balance.Credit != "0.00" || balance.ReservedCredit != "0.00" ||
		balance.AvailableCredit != "0.00" || balance.Amount != "0.00" || balance.Kind != "none" ||
		balance.ReceivedAt == "" {
		t.Fatalf("recorded balance snapshot = %+v", balance)
	}
}

func (j *suspensionJourney) stepBalancesGate() {
	t := j.t
	rec := journeyCall(t, j.app, "balances gate", http.MethodPost,
		"/api/v1/suspension-cases/"+j.caseRef+"/checks/balances", "checker-a2",
		journeyBody(t, "balances gate", map[string]any{"outcome": "passed"}))
	journeyStatus(t, "balances gate", rec, http.StatusOK)
	var c journeySuspensionCase
	journeyDecode(t, "balances gate", rec, &c)
	if c.State != "cleared" || c.Revision != 3 || len(c.Checks) != 3 {
		t.Fatalf("after balances gate = %+v", c)
	}
	for _, check := range c.Checks {
		if check.Outcome != "passed" {
			t.Fatalf("gate %s = %+v, want passed", check.Kind, check)
		}
	}
	balances := c.Checks[2]
	if balances.Kind != "balances" ||
		balances.Detail["source_revision"] != "acct-suspension-journey-1" ||
		balances.Detail["kind"] != "none" || balances.Detail["amount"] != "0.00" ||
		balances.Detail["available_credit"] != "0.00" || balances.Detail["currency"] != "example" {
		t.Fatalf("balances gate detail = %+v", balances.Detail)
	}

	checkRec := journeyCall(t, j.app, "read cleared case", http.MethodGet,
		"/api/v1/suspension-cases/"+j.caseRef, "checker-a2", "")
	journeyStatus(t, "read cleared case", checkRec, http.StatusOK)
	var check journeySuspensionCaseCheck
	journeyDecode(t, "read cleared case", checkRec, &check)
	if check.State != "cleared" || check.Revision != 3 || len(check.Gates) != 3 ||
		!slices.Equal(check.GatesPassed, []string{"open_cases", "unposted_returns", "balances"}) ||
		len(check.GatesOutstanding) != 0 || !check.SuspensionPermitted {
		t.Fatalf("cleared case check = %+v", check)
	}
}

func (j *suspensionJourney) stepRefuseSameActor() {
	t := j.t
	checkRec := journeyCall(t, j.app, "initiator case check", http.MethodGet,
		"/api/v1/suspension-cases/"+j.caseRef, testTokenCheckerA, "")
	journeyStatus(t, "initiator case check", checkRec, http.StatusOK)
	var check journeySuspensionCaseCheck
	journeyDecode(t, "initiator case check", checkRec, &check)
	if check.State != "cleared" || check.SuspensionPermitted {
		t.Fatalf("initiator case check = %+v, want not permitted", check)
	}

	before := j.snapshot()
	rec := journeyCall(t, j.app, "same-actor final approval", http.MethodPost,
		"/api/v1/suspension-cases/"+j.caseRef+"/approve", testTokenCheckerA,
		journeyBody(t, "same-actor final approval", map[string]any{"reason": "same actor approval"}))
	journeyProblem(t, "same-actor final approval", rec, http.StatusForbidden)
	if got := j.snapshot(); got != before {
		t.Fatalf("same-actor final approval changed state: %+v, want %+v", got, before)
	}
}

func (j *suspensionJourney) stepExecuteSuspension() {
	t := j.t
	rec := journeyCall(t, j.app, "final suspension approval", http.MethodPost,
		"/api/v1/suspension-cases/"+j.caseRef+"/approve", "checker-a2",
		journeyBody(t, "final suspension approval", map[string]any{"revision": 3}))
	journeyStatus(t, "final suspension approval", rec, http.StatusOK)
	var c journeySuspensionCase
	journeyDecode(t, "final suspension approval", rec, &c)
	if c.Reference != j.caseRef || c.Registration != j.vatRef || c.Taxpayer != j.taxpayerRef ||
		c.TaxType != "vat" || c.State != "executed" || c.Revision != 4 ||
		c.Supervisor != "principal-checker-a" || c.Reason != "temporary seasonal halt" ||
		c.FinalChecker != "principal-checker-a2" ||
		c.StartDate != j.today || c.ExecutedAt != "2026-12-15T12:00:00Z" || len(c.Checks) != 3 {
		t.Fatalf("executed case = %+v", c)
	}
	for _, check := range c.Checks {
		if check.Outcome != "passed" {
			t.Fatalf("executed gate %s = %+v, want passed", check.Kind, check)
		}
	}
}

func (j *suspensionJourney) stepPublicSuspended() {
	t := j.t
	public := journeyReadPublicValidity(t, j.app, "public suspended VAT validity", j.vat.FIN)
	if public.Valid || public.Status != "suspended" || public.Name != "" ||
		public.EffectiveDate != j.today || public.CessationDate != "" ||
		public.AnswerTime == "" || public.ConsultationRef == "" {
		t.Fatalf("public suspended VAT validity = %+v", public)
	}
	tinPublic := journeyReadPublicValidity(t, j.app, "public TIN validity after suspension", j.fx.TIN)
	if !tinPublic.Valid || tinPublic.Status != "active" {
		t.Fatalf("public TIN validity after suspension = %+v, want active taxpayer", tinPublic)
	}
	if got := journeyMembershipStates(t, j.app, j.fx.TIN, j.today); got != "vat=suspended,income_tax=active" {
		t.Fatalf("dated membership after suspension = %q", got)
	}
}

func (j *suspensionJourney) stepRefuseInvalidReinstatements() {
	t := j.t
	before := j.snapshot()
	path := "/api/v1/taxpayers/" + j.fx.TIN + "/tax-types/" + j.vatRef + "/status-requests"
	for _, tc := range []struct {
		name    string
		body    map[string]any
		pointer string
		reason  string
	}{
		{name: "missing supporting reference", body: map[string]any{
			"revision": 1, "proposed_state": "active", "reason": "supplies resumed", "event_date": j.today,
		}, pointer: "/supporting_reference", reason: "missing"},
		{name: "future reinstatement date", body: map[string]any{
			"revision": 1, "proposed_state": "active", "reason": "supplies resumed",
			"supporting_reference": "CURE-JOURNEY-1", "event_date": "2026-12-16",
		}, pointer: "/event_date", reason: "future_date"},
	} {
		rec := journeyCall(t, j.app, tc.name, http.MethodPost, path, testTokenApplicant1,
			journeyBody(t, tc.name, tc.body))
		journeyRequireProblemIssue(t, tc.name, rec, http.StatusUnprocessableEntity, tc.pointer, tc.reason)
		if got := j.snapshot(); got != before {
			t.Fatalf("%s changed state: %+v, want %+v", tc.name, got, before)
		}
	}
}

func (j *suspensionJourney) stepRequestReinstatement() {
	t := j.t
	rec := journeyCall(t, j.app, "request reinstatement", http.MethodPost,
		"/api/v1/taxpayers/"+j.fx.TIN+"/tax-types/"+j.vatRef+"/status-requests", testTokenApplicant1,
		journeyBody(t, "request reinstatement", map[string]any{
			"revision": 1, "proposed_state": "active", "reason": "supplies resumed",
			"supporting_reference": "CURE-JOURNEY-1", "event_date": j.today,
		}))
	journeyStatus(t, "request reinstatement", rec, http.StatusOK)
	var request journeyTypeStatusRequest
	journeyDecode(t, "request reinstatement", rec, &request)
	if request.Reference == "" || request.Registration != j.vatRef ||
		request.TargetRevision != 1 || request.PreviousState != "suspended" ||
		request.ProposedState != "active" || request.SupportingReference != "CURE-JOURNEY-1" ||
		request.EventDate != j.today || request.Owner != "principal-applicant-1" ||
		request.Maker != "principal-applicant-1" || request.DecisionState != "pending" {
		t.Fatalf("reinstatement request = %+v", request)
	}
	j.reactivateReqRef = request.Reference
}

func (j *suspensionJourney) stepApproveReinstatement() {
	t := j.t
	rec := journeyCall(t, j.app, "approve reinstatement", http.MethodPost,
		"/api/v1/taxpayers/"+j.fx.TIN+"/tax-types/"+j.vatRef+"/status-requests/"+j.reactivateReqRef+"/approve",
		testTokenCheckerA, journeyBody(t, "approve reinstatement", map[string]any{
			"revision": 1, "reason": "evidence verified",
		}))
	journeyStatus(t, "approve reinstatement", rec, http.StatusOK)
	var reg journeyTaxType
	journeyDecode(t, "approve reinstatement", rec, &reg)
	if reg.Reference != j.vatRef || reg.State != "active" || reg.EffectiveDate != j.today ||
		reg.EffectiveStart != j.today || reg.EffectiveEnd != "" {
		t.Fatalf("reinstated registration = %+v, want active from %s", reg, j.today)
	}
	found := false
	for _, request := range reg.StatusRequests {
		if request.Reference == j.reactivateReqRef {
			found = true
			if request.DecisionState != "approved" || request.DecidedBy != "principal-checker-a" ||
				request.DecisionReason != "evidence verified" || request.EffectiveDate != j.today {
				t.Fatalf("approved reinstatement request = %+v", request)
			}
		}
	}
	if !found {
		t.Fatalf("reinstatement response lacks %s: %+v", j.reactivateReqRef, reg.StatusRequests)
	}
}

func (j *suspensionJourney) stepPublicReinstated() {
	t := j.t
	public := journeyReadPublicValidity(t, j.app, "public reinstated VAT validity", j.vat.FIN)
	if !public.Valid || public.Status != "active" || public.Name != "" ||
		public.EffectiveDate != j.today || public.CessationDate != "" ||
		public.AnswerTime == "" || public.ConsultationRef == "" {
		t.Fatalf("public reinstated VAT validity = %+v", public)
	}
	if got := journeyMembershipStates(t, j.app, j.fx.TIN, j.today); got != "vat=active,income_tax=active" {
		t.Fatalf("dated membership after reinstatement = %q", got)
	}
}

func TestSuspendAndReinstateOneTaxTypeThroughProductionBuild(t *testing.T) {
	t.Parallel()
	a := startApp(t, newTestDatabase(t, "suspensionjourney").url)
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{})
	j := &suspensionJourney{
		t: t, app: a, fx: fx,
		taxpayerRef: fx.Application.Taxpayer.Reference,
		today:       a.clock.Now().UTC().Format(time.DateOnly),
	}
	j.vat = activateSuspensionJourneyType(t, a, fx, "vat", true)
	j.income = activateSuspensionJourneyType(t, a, fx, "income_tax", false)
	j.vatRef = j.vat.Reference
	expected := suspensionExpectedStates(j.today)
	steps := []struct {
		name string
		run  func()
		want suspensionJourneyState
	}{
		{name: "the taxpayer holds active VAT and income tax and the public answer says VAT is active", run: j.stepInitial, want: expected.active},
		{name: "invalid suspension proposals are refused naming each field without changing state", run: j.stepRefuseInvalidSuspensions, want: expected.active},
		{name: "the owner requests VAT suspension and it waits as one pending status request", run: j.stepRequestSuspension, want: expected.suspendedRequest},
		{name: "checker approval opens one clearance case and keeps VAT active", run: j.stepOpenClearanceCase, want: expected.openedCase},
		{name: "the final decision is refused before the clearance gates pass naming every pending gate", run: j.stepRefusePrematureFinal, want: expected.openedCase},
		{name: "the open-cases gate passes independently and repeating it is idempotent", run: j.stepOpenCasesGate, want: expected.oneGate},
		{name: "the unposted-returns gate passes as the second independent check", run: j.stepUnpostedReturnsGate, want: expected.twoGates},
		{name: "Accounting posts a dated zero balance for the VAT registration", run: j.stepPostBalanceSnapshot, want: expected.withBalance},
		{name: "the balances gate passes from the dated snapshot and clears the case for an independent checker", run: j.stepBalancesGate, want: expected.clearedCase},
		{name: "the supervisor who opened the case cannot take the final decision", run: j.stepRefuseSameActor, want: expected.clearedCase},
		{name: "the independent checker executes the suspension of VAT only", run: j.stepExecuteSuspension, want: expected.suspended},
		{name: "the public answer shows VAT suspended while the taxpayer stays active", run: j.stepPublicSuspended, want: expected.suspended},
		{name: "invalid reinstatement proposals are refused naming each field without changing state", run: j.stepRefuseInvalidReinstatements, want: expected.suspended},
		{name: "the owner requests reinstatement with a supporting reference", run: j.stepRequestReinstatement, want: expected.reinstatementRequested},
		{name: "independent approval reinstates VAT and queues filing resumption and certificate replacement", run: j.stepApproveReinstatement, want: expected.reinstated},
		{name: "the public answer is active again and both tax types are restored in dated membership", run: j.stepPublicReinstated, want: expected.reinstated},
	}
	for _, step := range steps {
		t.Logf("%s", step.name)
		step.run()
		if got := j.snapshot(); got != step.want {
			t.Fatalf("after %q state = %+v, want %+v", step.name, got, step.want)
		}
	}
}
