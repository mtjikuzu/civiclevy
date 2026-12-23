package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
)

// j30StatusRequest is the closure request view a screen reads after a
// proposal, decision or verification capture.
type j30StatusRequest struct {
	Reference           string   `json:"reference"`
	Registration        string   `json:"registration"`
	TargetRevision      int      `json:"target_revision"`
	PreviousState       string   `json:"previous_state"`
	ProposedState       string   `json:"proposed_state"`
	Reason              string   `json:"reason"`
	SupportingReference string   `json:"supporting_reference"`
	EventDate           string   `json:"event_date"`
	Maker               string   `json:"maker"`
	DecisionState       string   `json:"decision_state"`
	VerificationState   string   `json:"verification_state"`
	MissingProofs       []string `json:"missing_proofs"`
	TerminalOutcome     string   `json:"terminal_outcome"`
	ReviewState         string   `json:"review_state"`
	ReviewRevision      int      `json:"review_revision"`
}

// j30Verification is the scoped ground verification a screen shows for one
// closure case.
type j30Verification struct {
	Reference          string   `json:"reference"`
	CaseReference      string   `json:"case_reference"`
	Ground             string   `json:"ground"`
	Source             string   `json:"source"`
	Outcome            string   `json:"outcome"`
	EvidenceItems      []string `json:"evidence_items"`
	EvidenceReferences []string `json:"evidence_references"`
	MissingProofs      []string `json:"missing_proofs"`
	EventDate          string   `json:"event_date"`
	VerifiedBy         string   `json:"verified_by"`
}

// j30Registration is the type registration view returned by the finalisation
// and list routes.
type j30Registration struct {
	Reference         string             `json:"reference"`
	Taxpayer          string             `json:"taxpayer"`
	Type              string             `json:"type"`
	State             string             `json:"state"`
	EffectiveStart    string             `json:"effective_start"`
	EffectiveEnd      string             `json:"effective_end"`
	Archived          bool               `json:"archived"`
	ArchivedAt        string             `json:"archived_at"`
	TerminalEventDate string             `json:"terminal_event_date"`
	RetentionYears    int                `json:"retention_years"`
	RetentionUntil    string             `json:"retention_until"`
	ReadOnly          bool               `json:"read_only"`
	Revision          int                `json:"revision"`
	History           []j30HistoryEntry  `json:"history"`
	StatusRequests    []j30StatusRequest `json:"status_requests"`
}

type j30HistoryEntry struct {
	Action   string         `json:"action"`
	Actor    string         `json:"actor"`
	Office   string         `json:"office"`
	Reason   string         `json:"reason"`
	Metadata map[string]any `json:"metadata"`
}

// j30BalanceSnapshot is the recorded balance snapshot response Accounting
// receives.
type j30BalanceSnapshot struct {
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

// j30FilingInstruction is the queued Filing truncation instruction.
type j30FilingInstruction struct {
	Reference       string            `json:"reference"`
	CaseReference   string            `json:"case_reference"`
	Taxpayer        string            `json:"taxpayer"`
	EffectiveDate   string            `json:"effective_date"`
	DueIntervalDays int               `json:"due_interval_days"`
	Instruction     string            `json:"instruction"`
	Targets         []j30FilingTarget `json:"targets"`
}

type j30FilingTarget struct {
	Registration      string `json:"registration"`
	TaxType           string `json:"tax_type"`
	Frequency         string `json:"frequency"`
	FinalPeriodStart  string `json:"final_period_start"`
	OriginalPeriodEnd string `json:"original_period_end"`
	Obligation        string `json:"obligation"`
	FinalPeriodEnd    string `json:"final_period_end"`
	DueDate           string `json:"due_date"`
	CancelledFrom     string `json:"cancelled_from"`
}

type j30VerificationResult struct {
	SignatureValid bool `json:"signature_valid"`
	Lapsed         bool `json:"lapsed"`
	Current        bool `json:"current"`
}

type j30Fixture struct {
	taxpayerRef string
	tin         string
	vatRef      string
	incomeRef   string
}

// j30State is the durable state checked after every named step: both tax type
// accounts, the closure request, its reservation, balance gate, snapshots,
// Filing instruction, the three credentials, closure documents and closure
// evidence.
type j30State struct {
	vat                    string
	income                 string
	request                string
	reservations           int64
	balanceGate            string
	snapshots              int64
	truncations            int64
	vatCredential          string
	incomeCredential       string
	registrationCredential string
	closureDocuments       string
	notices                int64
	certificates           int64
	closureHistory         int64
}

// j30Journey carries one closure case through its production-build steps.
type j30Journey struct {
	t            *testing.T
	a            *app
	fx           j30Fixture
	today        string
	verification map[string]any
	requestRef   string
}

// TestJ30CloseOneTaxTypeJourney follows one taxpayer closing VAT while income
// tax stays active, on the production build. The owner and an incomplete
// proposal are refused, the maker submits documentary closure evidence, the
// service role posts stale and then current balance evidence, the daily
// recheck clears the balance gate, an independent checker finalises the
// closure, only the VAT credential is revoked and the owner downloads the
// closure certificate and notice.
func TestJ30CloseOneTaxTypeJourney(t *testing.T) {
	t.Parallel()
	a := startAppWithEventDelivery(t, newTestDatabase(t, "j30").url, true)
	fx := j30PrepareTaxpayer(t, a)
	today := testInstant.Format(time.DateOnly)
	journey := &j30Journey{
		t: t, a: a, fx: fx, today: today,
		verification: map[string]any{
			"source":              "documentary_evidence",
			"evidence_items":      []string{"closure_evidence"},
			"evidence_references": []string{"CESS-J30"},
			"event_date":          today,
		},
	}

	ready := j30ReadyState()
	proposed := ready
	proposed.request = "pending"
	proposed.reservations = 1
	proposed.balanceGate = "failed:balance_unavailable"
	proposed.truncations = 1
	stale := proposed
	stale.balanceGate = "failed:balance_stale"
	stale.snapshots = 1
	cleared := stale
	cleared.balanceGate = "passed:zero_balance"
	cleared.snapshots = 2
	closed := cleared
	closed.vat = "state=closed end=" + today + " archived=" + today + " terminal=" + today + " years=10 until=2036-12-15"
	closed.request = "approved"
	closed.reservations = 0
	closed.vatCredential = "invalid:" + today
	closed.closureDocuments = "deregistration_certificate:valid:vat,deregistration_notice:valid:vat"
	closed.notices = 1
	closed.certificates = 1
	closed.closureHistory = 1

	steps := []struct {
		name string
		act  func()
		want j30State
	}{
		{"the owner cannot request closure of one tax type", journey.ownerCannotRequestClosure, ready},
		{"a closure request without a supporting reference is refused naming the field", journey.missingSupportingReferenceRefused, ready},
		{"a closure request with a future event date is refused naming the field", journey.futureEventDateRefused, ready},
		{"the maker requests closure of VAT with documentary evidence", journey.makerRequestsClosure, proposed},
		{"approval before Accounting balance evidence is refused naming the balance gate", journey.approvalBeforeBalanceEvidenceRefused, proposed},
		{"a prior-day snapshot is stale and the daily recheck leaves the gate failed", journey.staleSnapshotLeavesGateFailed, stale},
		{"approval with stale balance evidence is refused naming the balance gate", journey.staleApprovalRefused, stale},
		{"Accounting posts today's confirmed zero snapshot and the daily recheck clears the gate", journey.zeroSnapshotClearsGate, cleared},
		{"the proposing maker cannot finalise the closure", journey.makerCannotFinalise, cleared},
		{"an independent checker finalises the closure of VAT only", journey.checkerFinalisesClosure, closed},
		{"the archived type and untouched income type read back with the closure record", journey.readsBackArchivedTypes, closed},
		{"the owner downloads the VAT closure certificate and notice", journey.ownerDownloadsClosureDocuments, closed},
		{"public credential checks show VAT revoked and income tax still current", journey.publicCredentialChecks, closed},
	}
	for _, step := range steps {
		t.Logf("%s", step.name)
		step.act()
		state := j30Snapshot(t, a, fx, journey.requestRef)
		j30Require(t, step.name, state == step.want, "state = %+v, want %+v", state, step.want)
	}
}

func j30ReadyState() j30State {
	return j30State{
		vat:                    "state=active end= archived= terminal= years=0 until=",
		income:                 "state=active end= archived= terminal= years=0 until=",
		request:                "",
		reservations:           0,
		balanceGate:            "none",
		snapshots:              0,
		truncations:            0,
		vatCredential:          "valid:",
		incomeCredential:       "valid:",
		registrationCredential: "valid:",
		closureDocuments:       "",
		notices:                0,
		certificates:           0,
		closureHistory:         0,
	}
}

func (j *j30Journey) statusPath() string {
	return j30TypeStatusPath(j.fx.tin, j.fx.vatRef)
}

func (j *j30Journey) approvePath() string {
	return j.statusPath() + "/" + j.requestRef + "/approve"
}

func (j *j30Journey) ownerCannotRequestClosure() {
	j.t.Helper()
	resp := j30Post(j.t, j.a, testTokenApplicant1, j.statusPath(), map[string]any{
		"revision": 1, "proposed_state": "closed",
		"reason": "Owner closure request", "supporting_reference": "CESS-J30",
		"event_date": j.today, "verification": j.verification,
	})
	j30AssertProblem(j.t, resp, http.StatusForbidden)
}

func (j *j30Journey) missingSupportingReferenceRefused() {
	j.t.Helper()
	resp := j30Post(j.t, j.a, testTokenMakerA, j.statusPath(), map[string]any{
		"revision": 1, "proposed_state": "closed",
		"reason": "Type cessation", "event_date": j.today,
	})
	j30AssertProblem(j.t, resp, http.StatusUnprocessableEntity,
		api.FieldError{Pointer: "/supporting_reference", Reason: "missing"})
}

func (j *j30Journey) futureEventDateRefused() {
	j.t.Helper()
	resp := j30Post(j.t, j.a, testTokenMakerA, j.statusPath(), map[string]any{
		"revision": 1, "proposed_state": "closed",
		"reason": "Type cessation", "supporting_reference": "CESS-J30",
		"event_date": "2026-12-16",
	})
	j30AssertProblem(j.t, resp, http.StatusUnprocessableEntity,
		api.FieldError{Pointer: "/event_date", Reason: "future_date"})
}

func (j *j30Journey) makerRequestsClosure() {
	t, a, fx := j.t, j.a, j.fx
	t.Helper()
	resp := j30Post(t, a, testTokenMakerA, j.statusPath(), map[string]any{
		"revision": 1, "proposed_state": "closed",
		"reason":               "Cessation of VAT registration",
		"supporting_reference": "CESS-J30", "event_date": j.today,
		"verification": j.verification,
	})
	j30ExpectStatus(t, "propose VAT closure", resp, http.StatusOK)
	var request j30StatusRequest
	j30Decode(t, resp, &request)
	j.requestRef = request.Reference
	requestRef := j.requestRef
	j30Require(t, "closure request reference is present", requestRef != "", "response=%+v", request)
	j30Require(t, "closure request registration", request.Registration == fx.vatRef, "got %q", request.Registration)
	j30Require(t, "closure request transition", request.PreviousState == "active" && request.ProposedState == "closed", "%+v", request)
	j30Require(t, "closure request maker", request.Maker == "principal-maker-a", "got %q", request.Maker)
	j30Require(t, "closure request state", request.DecisionState == "pending" && request.ReviewState == "pending" && request.ReviewRevision == 1, "%+v", request)
	j30Require(t, "closure verification", request.VerificationState == "confirmed" && request.TerminalOutcome == "closure" && len(request.MissingProofs) == 0, "%+v", request)
	j30Require(t, "closure evidence reference", request.SupportingReference == "CESS-J30" && request.EventDate == j.today, "%+v", request)

	verified := j30Get(t, a, testTokenApplicant1, j.statusPath()+"/"+requestRef+"/verification")
	j30ExpectStatus(t, "read closure verification", verified, http.StatusOK)
	var view j30Verification
	j30Decode(t, verified, &view)
	j30Require(t, "verification view",
		view.CaseReference == requestRef && view.Ground == "closure" && view.Source == "documentary_evidence" &&
			view.Outcome == "confirmed" && len(view.MissingProofs) == 0 &&
			view.EventDate == j.today && view.VerifiedBy == "principal-maker-a" &&
			len(view.EvidenceItems) == 1 && view.EvidenceItems[0] == "closure_evidence" &&
			len(view.EvidenceReferences) == 1 && view.EvidenceReferences[0] == "CESS-J30",
		"verification=%+v", view)
	j30AssertTruncation(t, a, fx, requestRef, j.today)
}

func (j *j30Journey) approvalBeforeBalanceEvidenceRefused() {
	j.t.Helper()
	resp := j30Post(j.t, j.a, testTokenCheckerA, j.approvePath(),
		map[string]any{"revision": 1, "reason": "Independent closure review"})
	j30AssertBlocked(j.t, resp, "balances:balance_unavailable")
}

func (j *j30Journey) staleSnapshotLeavesGateFailed() {
	j.t.Helper()
	snapshot := j30PostBalance(j.t, j.a, j.fx.vatRef, map[string]any{
		"currency": "example", "cutoff": testInstant.AddDate(0, 0, -1).Format(time.RFC3339Nano),
		"source_revision": "acct-j30-stale",
		"debit":           "0", "credit": "0", "reserved_credit": "0",
	})
	j30Require(j.t, "stale snapshot response",
		snapshot.Registration == j.fx.vatRef && snapshot.TaxType == "vat" &&
			snapshot.Currency == "example" && snapshot.SourceRevision == "acct-j30-stale" &&
			snapshot.Debit == "0.00" && snapshot.Credit == "0.00" && snapshot.ReservedCredit == "0.00" &&
			snapshot.AvailableCredit == "0.00" && snapshot.Amount == "0.00" && snapshot.Kind == "none" &&
			snapshot.Cutoff == testInstant.AddDate(0, 0, -1).Format(time.RFC3339) &&
			snapshot.ReceivedAt == testInstant.Format(time.RFC3339),
		"snapshot=%+v", snapshot)
	j30DailyRun(j.t, j.a, j.today)
}

func (j *j30Journey) staleApprovalRefused() {
	j.t.Helper()
	resp := j30Post(j.t, j.a, testTokenCheckerA, j.approvePath(),
		map[string]any{"revision": 1, "reason": "Independent closure review"})
	j30AssertBlocked(j.t, resp, "balances:balance_stale")
}

func (j *j30Journey) zeroSnapshotClearsGate() {
	j.t.Helper()
	snapshot := j30PostBalance(j.t, j.a, j.fx.vatRef, map[string]any{
		"currency": "example", "cutoff": testInstant.Format(time.RFC3339Nano),
		"source_revision": "acct-j30-zero",
		"debit":           "0", "credit": "0", "reserved_credit": "0",
	})
	j30Require(j.t, "cleared snapshot response",
		snapshot.Registration == j.fx.vatRef && snapshot.TaxType == "vat" &&
			snapshot.Currency == "example" && snapshot.SourceRevision == "acct-j30-zero" &&
			snapshot.Debit == "0.00" && snapshot.Credit == "0.00" && snapshot.ReservedCredit == "0.00" &&
			snapshot.AvailableCredit == "0.00" && snapshot.Amount == "0.00" && snapshot.Kind == "none" &&
			snapshot.Cutoff == testInstant.Format(time.RFC3339) &&
			snapshot.ReceivedAt == testInstant.Format(time.RFC3339),
		"snapshot=%+v", snapshot)
	j30DailyRun(j.t, j.a, j.today)
}

func (j *j30Journey) makerCannotFinalise() {
	j.t.Helper()
	resp := j30Post(j.t, j.a, testTokenMakerA, j.approvePath(),
		map[string]any{"revision": 1, "reason": "Self approval attempt"})
	j30AssertProblem(j.t, resp, http.StatusForbidden)
}

func (j *j30Journey) checkerFinalisesClosure() {
	t, a, fx := j.t, j.a, j.fx
	t.Helper()
	resp := j30Post(t, a, testTokenCheckerA, j.approvePath(),
		map[string]any{"revision": 1, "reason": "Independent closure review"})
	j30ExpectStatus(t, "approve VAT closure", resp, http.StatusOK)
	var closed j30Registration
	j30Decode(t, resp, &closed)
	j30Require(t, "closed VAT view",
		closed.Reference == fx.vatRef && closed.Type == "vat" && closed.State == "closed" &&
			closed.EffectiveEnd == j.today && closed.Archived && closed.ArchivedAt == testInstant.Format(time.RFC3339) &&
			closed.TerminalEventDate == j.today && closed.RetentionYears == 10 &&
			closed.RetentionUntil == "2036-12-15" && closed.ReadOnly,
		"closed=%+v", closed)
	j30Require(t, "archive closure references",
		j30Scalar(t, a, `SELECT closure_request || ':' || closure_evidence FROM type_registration WHERE reference = $1`, fx.vatRef) == j.requestRef+":CESS-J30",
		"archive references mismatch")
	j30WaitFor(t, "closure certificate and notice", func() (bool, error) {
		var count int64
		err := a.store.QueryRow(t.Context(),
			`SELECT count(*) FROM issued_credential
			 WHERE taxpayer = $1 AND kind IN ('deregistration_certificate', 'deregistration_notice')
			   AND tax_type = 'vat' AND status = 'valid'`, fx.taxpayerRef).Scan(&count)
		return count == 2, err
	})
}

func (j *j30Journey) readsBackArchivedTypes() {
	t, a, fx := j.t, j.a, j.fx
	t.Helper()
	resp := j30Get(t, a, testTokenApplicant1, "/api/v1/taxpayers/"+fx.tin+"/tax-types")
	j30ExpectStatus(t, "read tax types", resp, http.StatusOK)
	var registrations []j30Registration
	j30Decode(t, resp, &registrations)
	vat, income := j30FindType(t, registrations, "vat"), j30FindType(t, registrations, "income_tax")
	j30Require(t, "read-back VAT",
		vat.Reference == fx.vatRef && vat.State == "closed" && vat.EffectiveEnd == j.today &&
			vat.Archived && vat.ReadOnly && vat.RetentionYears == 10 && vat.RetentionUntil == "2036-12-15",
		"vat=%+v", vat)
	j30Require(t, "read-back income tax",
		income.Reference == fx.incomeRef && income.State == "active" &&
			income.EffectiveEnd == "" && !income.Archived && !income.ReadOnly,
		"income=%+v", income)
	j30AssertClosureRecord(t, vat, fx.vatRef, j.requestRef, j.today)
	for _, entry := range income.History {
		j30Require(t, "income tax has no closure history", entry.Action != "type_registration_closed", "%+v", entry)
	}
}

func (j *j30Journey) ownerDownloadsClosureDocuments() {
	t, a := j.t, j.a
	t.Helper()
	for _, kind := range []string{"certificate", "notice"} {
		path := "/api/v1/profile/closures/" + j.requestRef + "/" + kind
		other := j30Get(t, a, testTokenApplicant2, path)
		j30ExpectStatus(t, "other applicant closure "+kind, other, http.StatusNotFound)
		resp := j30Get(t, a, testTokenApplicant1, path)
		j30ExpectStatus(t, "owner closure "+kind, resp, http.StatusOK)
		j30Require(t, "closure "+kind+" headers",
			strings.HasPrefix(resp.Header.Get("Content-Type"), "application/pdf") &&
				resp.Header.Get("Cache-Control") == "no-store" &&
				strings.Contains(resp.Header.Get("Content-Disposition"), "deregistration-"+kind+".pdf"),
			"headers=%v", resp.Header)
		for _, field := range []string{
			"/StructTreeRoot", "/Alt ", "(Deregistration " + kind + ")",
			"15 December 2026", "Closure scope: Tax type vat",
		} {
			j30Require(t, "closure "+kind+" contains "+field,
				bytes.Contains(resp.Body, []byte(field)), "body=%s", resp.Body)
		}
	}
}

func (j *j30Journey) publicCredentialChecks() {
	t, a, fx := j.t, j.a, j.fx
	t.Helper()
	vatSerial := j30Scalar(t, a,
		`SELECT serial FROM issued_credential WHERE taxpayer = $1 AND kind = 'tax_type' AND tax_type = 'vat' AND status = 'invalid'`, fx.taxpayerRef)
	incomeSerial := j30Scalar(t, a,
		`SELECT serial FROM issued_credential WHERE taxpayer = $1 AND kind = 'tax_type' AND tax_type = 'income_tax' AND status = 'valid'`, fx.taxpayerRef)
	j30Require(t, "credential serials are present", vatSerial != "" && incomeSerial != "", "vat=%q income=%q", vatSerial, incomeSerial)
	vatCheck := j30VerifyCredential(t, a, vatSerial)
	j30Require(t, "revoked VAT credential check",
		vatCheck.SignatureValid && !vatCheck.Current && !vatCheck.Lapsed, "vat=%+v", vatCheck)
	incomeCheck := j30VerifyCredential(t, a, incomeSerial)
	j30Require(t, "current income credential check",
		incomeCheck.SignatureValid && incomeCheck.Current && !incomeCheck.Lapsed, "income=%+v", incomeCheck)
}

// j30PrepareTaxpayer registers and approves an organisation, verifies its
// turnover proof, activates VAT and income tax and waits for the production
// event dispatcher to issue the registration and type credentials.
func j30PrepareTaxpayer(t *testing.T, a *app) j30Fixture {
	t.Helper()
	created := j30Post(t, a, testTokenApplicant1, "/api/v1/parties/drafts",
		map[string]any{"kind": "organisation", "purpose": "full", "profile": validOrganisationProfile()})
	j30ExpectStatus(t, "create organisation draft", created, http.StatusCreated)
	var draft draftResponse
	j30Decode(t, created, &draft)
	submitted := j30Post(t, a, testTokenApplicant1, "/api/v1/registrations/"+draft.Reference+"/submit",
		map[string]any{"revision": 1})
	j30ExpectStatus(t, "submit organisation registration", submitted, http.StatusOK)
	approved := j30Post(t, a, testTokenCheckerA, "/api/v1/registrations/"+draft.Reference+"/approve",
		map[string]any{"revision": 1})
	j30ExpectStatus(t, "approve organisation registration", approved, http.StatusOK)
	var completed applicationResponse
	j30Decode(t, approved, &completed)
	j30Require(t, "approved taxpayer", completed.State == "completed" && completed.Taxpayer != nil &&
		completed.TaxpayerRef != "" && completed.Taxpayer.TIN != "", "application=%+v", completed)
	tin, taxpayer := completed.Taxpayer.TIN, completed.TaxpayerRef

	evidencePath := "/api/v1/parties/drafts/" + draft.Reference + "/evidence"
	uploaded := j30Post(t, a, testTokenApplicant1, evidencePath, map[string]any{
		"revision": 1, "reference": "TURNOVERPROOF", "media_type": "application/pdf",
		"content": []byte("%PDF-1.7\nscan\n%%EOF"),
	})
	j30ExpectStatus(t, "upload turnover proof", uploaded, http.StatusCreated)
	verified := j30Post(t, a, testTokenCheckerA, evidencePath+"/TURNOVERPROOF",
		map[string]any{"revision": 1, "version": 1, "action": "verify"})
	j30ExpectStatus(t, "verify turnover proof", verified, http.StatusOK)

	today := testInstant.Format(time.DateOnly)
	requested := j30Post(t, a, testTokenApplicant1, "/api/v1/taxpayers/"+tin+"/tax-types",
		map[string]any{"selections": []any{
			map[string]any{"type": "vat", "requested_start": today},
			map[string]any{"type": "income_tax", "requested_start": today},
		}})
	j30ExpectStatus(t, "request VAT and income tax", requested, http.StatusOK)
	var batch typeRegistrationBatch
	j30Decode(t, requested, &batch)
	j30Require(t, "tax type batch", batch.TIN == tin && len(batch.Registrations) == 2, "batch=%+v", batch)
	references := map[string]string{}
	for _, registration := range batch.Registrations {
		references[registration.Type] = registration.Reference
		approvedType := j30Post(t, a, testTokenCheckerA,
			"/api/v1/taxpayers/"+tin+"/tax-types/"+registration.Reference+"/approve",
			map[string]any{"revision": 1})
		j30ExpectStatus(t, "approve "+registration.Type, approvedType, http.StatusOK)
		var active typeRegistration
		j30Decode(t, approvedType, &active)
		j30Require(t, "activated "+registration.Type, active.State == "active" && active.Type == registration.Type, "registration=%+v", active)
	}
	fx := j30Fixture{taxpayerRef: taxpayer, tin: tin, vatRef: references["vat"], incomeRef: references["income_tax"]}
	j30Require(t, "activated type references", fx.vatRef != "" && fx.incomeRef != "", "references=%v", references)
	j30WaitFor(t, "registration and tax type credentials", func() (bool, error) {
		var count int64
		err := a.store.QueryRow(t.Context(),
			`SELECT count(*) FROM issued_credential
			 WHERE taxpayer = $1 AND status = 'valid'
			   AND ((kind = 'registration' AND tax_type = '')
			        OR (kind = 'tax_type' AND tax_type IN ('vat', 'income_tax')))`, taxpayer).Scan(&count)
		return count == 3, err
	})
	return fx
}

func j30TypeStatusPath(tin, registration string) string {
	return "/api/v1/taxpayers/" + tin + "/tax-types/" + registration + "/status-requests"
}

func j30Snapshot(t *testing.T, a *app, fx j30Fixture, request string) j30State {
	t.Helper()
	return j30State{
		vat:                    j30TypeRow(t, a, fx.vatRef),
		income:                 j30TypeRow(t, a, fx.incomeRef),
		request:                j30Scalar(t, a, `SELECT COALESCE((SELECT decision_state FROM type_registration_status_request WHERE reference = $1), '')`, request),
		reservations:           j30Count(t, a, `SELECT count(*) FROM registration_reservation WHERE registration = $1 AND holder_kind = 'closure'`, fx.vatRef),
		balanceGate:            j30Scalar(t, a, `SELECT COALESCE((SELECT outcome || ':' || reason FROM deregistration_clearance_gate WHERE case_ref = $1 AND gate_kind = 'balances'), 'none')`, request),
		snapshots:              j30Count(t, a, `SELECT count(*) FROM registration_balance_snapshot WHERE registration = $1`, fx.vatRef),
		truncations:            j30Count(t, a, `SELECT count(*) FROM deregistration_filing_instruction WHERE case_ref = $1 AND instruction = 'truncate'`, request),
		vatCredential:          j30Credential(t, a, fx.taxpayerRef, "tax_type", "vat"),
		incomeCredential:       j30Credential(t, a, fx.taxpayerRef, "tax_type", "income_tax"),
		registrationCredential: j30Credential(t, a, fx.taxpayerRef, "registration", ""),
		closureDocuments:       j30Scalar(t, a, `SELECT COALESCE(string_agg(kind || ':' || status || ':' || tax_type, ',' ORDER BY kind), '') FROM issued_credential WHERE taxpayer = $1 AND kind IN ('deregistration_certificate', 'deregistration_notice')`, fx.taxpayerRef),
		notices:                j30EventCount(t, a, "deregistration_notice", fx.vatRef),
		certificates:           j30EventCount(t, a, "deregistration_certificate", fx.vatRef),
		closureHistory:         j30Count(t, a, `SELECT count(*) FROM history_record WHERE target = $1 AND action = 'type_registration_closed'`, fx.vatRef),
	}
}

func j30TypeRow(t *testing.T, a *app, reference string) string {
	t.Helper()
	return j30Scalar(t, a,
		`SELECT 'state=' || state ||
		        ' end=' || COALESCE(to_char(effective_end, 'YYYY-MM-DD'), '') ||
		        ' archived=' || COALESCE(to_char(archived_at, 'YYYY-MM-DD'), '') ||
		        ' terminal=' || COALESCE(to_char(terminal_event_date, 'YYYY-MM-DD'), '') ||
		        ' years=' || retention_years ||
		        ' until=' || COALESCE(to_char(retention_until, 'YYYY-MM-DD'), '')
		 FROM type_registration WHERE reference = $1`, reference)
}

func j30Credential(t *testing.T, a *app, taxpayer, kind, taxType string) string {
	t.Helper()
	return j30Scalar(t, a,
		`SELECT COALESCE(string_agg(status || ':' || COALESCE(to_char(invalidation_effective_date, 'YYYY-MM-DD'), ''), ',' ORDER BY reference), 'none')
		 FROM issued_credential WHERE taxpayer = $1 AND kind = $2 AND tax_type = $3`,
		taxpayer, kind, taxType)
}

func j30EventCount(t *testing.T, a *app, eventType, registration string) int64 {
	t.Helper()
	return j30Count(t, a,
		`SELECT count(*) FROM domain_events_outbox
		 WHERE event_type = 'io.civiclevy.registry.' || $1 AND data->>'effective_date' = $2
		   AND data->>'registration_reference' = $3 AND data->>'tax_type' = 'vat'`,
		eventType, testInstant.Format(time.DateOnly), registration)
}

func j30Scalar(t *testing.T, a *app, query string, args ...any) string {
	t.Helper()
	var out string
	if err := a.store.QueryRow(t.Context(), query, args...).Scan(&out); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return out
}

func j30Count(t *testing.T, a *app, query string, args ...any) int64 {
	t.Helper()
	var out int64
	if err := a.store.QueryRow(t.Context(), query, args...).Scan(&out); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return out
}

func j30Send(t *testing.T, a *app, token, method, path, body string) httpResult {
	t.Helper()
	resp, err := a.do(t.Context(), method, path, token, body, "")
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	return resp
}

func j30Get(t *testing.T, a *app, token, path string) httpResult {
	t.Helper()
	return j30Send(t, a, token, http.MethodGet, path, "")
}

func j30Post(t *testing.T, a *app, token, path string, body any) httpResult {
	t.Helper()
	encoded, err := encodeBody(body)
	if err != nil {
		t.Fatalf("encode POST %s: %v", path, err)
	}
	return j30Send(t, a, token, http.MethodPost, path, encoded)
}

func j30ExpectStatus(t *testing.T, step string, resp httpResult, want int) {
	t.Helper()
	if err := expectStatus(step, resp, want); err != nil {
		t.Fatal(err)
	}
}

func j30Decode(t *testing.T, resp httpResult, out any) {
	t.Helper()
	if err := json.Unmarshal(resp.Body, out); err != nil {
		t.Fatalf("decode body %q: %v", resp.Body, err)
	}
}

func j30Require(t *testing.T, label string, condition bool, format string, args ...any) {
	t.Helper()
	if !condition {
		t.Fatalf("%s: %s", label, fmt.Sprintf(format, args...))
	}
}

func j30AssertProblem(t *testing.T, resp httpResult, status int, want ...api.FieldError) {
	t.Helper()
	if err := checkProblem("problem", resp, status); err != nil {
		t.Fatal(err)
	}
	var problem api.Problem
	j30Decode(t, resp, &problem)
	j30Require(t, "problem names the refusal", problem.Detail != "", "problem=%+v", problem)
	for _, expected := range want {
		found := false
		for _, got := range problem.Errors {
			if got.Pointer == expected.Pointer && got.Reason == expected.Reason &&
				(expected.Detail == "" || got.Detail == expected.Detail) {
				found = true
			}
		}
		j30Require(t, "problem names the field or rule", found,
			"errors=%+v, want %+v", problem.Errors, expected)
	}
	if len(want) > 0 {
		j30Require(t, "problem field count", len(problem.Errors) == len(want), "errors=%+v, want %+v", problem.Errors, want)
	}
}

func j30AssertBlocked(t *testing.T, resp httpResult, want string) {
	t.Helper()
	if err := checkProblem("blocked closure approval", resp, http.StatusConflict); err != nil {
		t.Fatal(err)
	}
	var problem api.Problem
	j30Decode(t, resp, &problem)
	j30Require(t, "blocked closure issue count", len(problem.Errors) == 1, "problem=%+v errors=%+v", problem, problem.Errors)
	j30Require(t, "blocked closure names the balance gate",
		problem.Errors[0].Pointer == "/clearance" && problem.Errors[0].Reason == "clearance_blocked" &&
			problem.Errors[0].Detail == want,
		"issue=%+v, want /clearance clearance_blocked %s", problem.Errors[0], want)
}

func j30PostBalance(t *testing.T, a *app, registration string, body map[string]any) j30BalanceSnapshot {
	t.Helper()
	resp := j30Post(t, a, testTokenService,
		"/api/v1/registrations/"+registration+"/balance-snapshots", body)
	j30ExpectStatus(t, "post balance snapshot", resp, http.StatusOK)
	var snapshot j30BalanceSnapshot
	j30Decode(t, resp, &snapshot)
	return snapshot
}

func j30DailyRun(t *testing.T, a *app, day string) {
	t.Helper()
	resp := j30Post(t, a, testTokenService, "/api/v1/due-work", map[string]any{"date": day})
	j30ExpectStatus(t, "daily recheck", resp, http.StatusOK)
	var result struct {
		Date string `json:"date"`
		Day  string `json:"day"`
	}
	j30Decode(t, resp, &result)
	j30Require(t, "daily recheck date", result.Date == day && result.Day == day, "result=%+v", result)
}

func j30AssertTruncation(t *testing.T, a *app, fx j30Fixture, request, today string) {
	t.Helper()
	var instruction j30FilingInstruction
	j30Decode(t, httpResult{Body: []byte(j30Scalar(t, a,
		`SELECT payload::text FROM deregistration_filing_instruction WHERE case_ref = $1 AND instruction = 'truncate'`, request))}, &instruction)
	j30Require(t, "truncation instruction",
		instruction.Reference == request+"-filing-truncate" && instruction.CaseReference == request &&
			instruction.Taxpayer == fx.taxpayerRef && instruction.EffectiveDate == today &&
			instruction.DueIntervalDays == 10 && instruction.Instruction == "truncate" &&
			len(instruction.Targets) == 1,
		"instruction=%+v", instruction)
	target := instruction.Targets[0]
	j30Require(t, "truncation target",
		target.Registration == fx.vatRef && target.TaxType == "vat" && target.Frequency == "monthly" &&
			target.FinalPeriodStart == today && target.FinalPeriodEnd == today &&
			target.OriginalPeriodEnd == "2026-12-31" && target.Obligation == "vat-2026-12" &&
			target.DueDate == "2026-12-25" && target.CancelledFrom == "2027-01-01",
		"target=%+v", target)
}

func j30FindType(t *testing.T, registrations []j30Registration, taxType string) j30Registration {
	t.Helper()
	for _, registration := range registrations {
		if registration.Type == taxType {
			return registration
		}
	}
	t.Fatalf("tax type %s missing from %+v", taxType, registrations)
	return j30Registration{}
}

func j30AssertClosureRecord(t *testing.T, vat j30Registration, registration, request, today string) {
	t.Helper()
	closedRequests := 0
	for _, status := range vat.StatusRequests {
		if status.Reference == request && status.ProposedState == "closed" &&
			status.DecisionState == "approved" && status.VerificationState == "confirmed" {
			closedRequests++
		}
	}
	j30Require(t, "closed request on the archived type", closedRequests == 1, "status requests=%+v", vat.StatusRequests)
	closedEntries := 0
	for _, entry := range vat.History {
		if entry.Action != "type_registration_closed" {
			continue
		}
		closedEntries++
		j30Require(t, "closure history metadata",
			entry.Metadata["effective_date"] == today && entry.Metadata["retention_years"] == float64(10) &&
				entry.Metadata["retention_until"] == "2036-12-15" && entry.Metadata["read_only"] == true &&
				entry.Metadata["registration"] == registration && entry.Metadata["tax_type"] == "vat",
			"metadata=%+v", entry.Metadata)
	}
	j30Require(t, "closure history entry count", closedEntries == 1, "history=%+v", vat.History)
}

func j30VerifyCredential(t *testing.T, a *app, serial string) j30VerificationResult {
	t.Helper()
	resp := j30Get(t, a, "", "/v/"+serial)
	j30ExpectStatus(t, "public credential verification", resp, http.StatusOK)
	var result j30VerificationResult
	j30Decode(t, resp, &result)
	return result
}

func j30WaitFor(t *testing.T, what string, check func() (bool, error)) {
	t.Helper()
	for range 500 {
		ok, err := check()
		if err != nil {
			t.Fatalf("wait for %s: %v", what, err)
		}
		if ok {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}
