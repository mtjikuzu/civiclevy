package e2e

import (
	"net/http"
	"strconv"
	"testing"
	"time"
)

const (
	j50DeathEvidence = "DEATH-501"
	j50ApprovalNote  = "death certificate reviewed"
)

type j50State struct {
	Taxpayer     string
	Requests     string
	Types        string
	Applications string
	Identity     string
}

type j50Journey struct {
	t              *testing.T
	a              *app
	fx             approvedTaxpayer
	taxpayerRef    string
	today          string
	futureStart    string
	caseRef        string
	draftRef       string
	pendingTypeRef string
}

// TestJ50DeathJourneyThroughProductionRoutes records an officer death with a
// certificate and evidence after a future-dated proposal is refused. The maker
// cannot approve the death; an independent checker approves it, the pending
// tax type and amendment are cancelled, VAT closes, identity archives and the
// taxpayer becomes a read-only deceased record whose status a screen can read.
func TestJ50DeathJourneyThroughProductionRoutes(t *testing.T) {
	t.Parallel()
	j := j50Start(t)
	base := j50State{
		Taxpayer: "active:1:", Types: "vat=active:",
		Identity: "active",
	}
	prepared := j50State{
		Taxpayer: "active:1:", Requests: "",
		Types:        "income_tax=approved:,vat=active:",
		Applications: "draft", Identity: "active",
	}
	pending := j50State{
		Taxpayer:     "active:1:",
		Requests:     "pending:deceased:staff:pending/1:confirmed",
		Types:        "income_tax=approved:,vat=active:",
		Applications: "draft", Identity: "active",
	}
	deceased := j50State{
		Taxpayer:     "deceased:1:" + j.today,
		Requests:     "approved:deceased:staff:pending/1:confirmed",
		Types:        "income_tax=cancelled:,vat=closed:" + j.today,
		Applications: "cancelled", Identity: "archived",
	}

	steps := []struct {
		name string
		act  func()
		want j50State
	}{
		{"the taxpayer has an active VAT registration", j.assertRegistered, base},
		{"the owner requests another tax type and opens an amendment", j.createsPendingWork, prepared},
		{"a future death date is refused naming the field and changes nothing", j.refusesFutureDeath, prepared},
		{"a maker records the death with certificate evidence", j.recordsDeath, pending},
		{"the proposing maker cannot approve the death", j.refusesMakerApproval, pending},
		{"an independent checker approves the death and closes pending work", j.approvesDeath, deceased},
		{"the owner and staff read the archived deceased status", j.readsDeceasedStatus, deceased},
	}
	for _, step := range steps {
		t.Logf("%s", step.name)
		step.act()
		if got := j.snapshot(); got != step.want {
			t.Fatalf("%s state = %+v, want %+v", step.name, got, step.want)
		}
	}
}

func j50Start(t *testing.T) *j50Journey {
	t.Helper()
	a := startApp(t, newTestDatabase(t, "j50death").url)
	fx := registerTaxpayerWithVAT(t, a, registrationSetup{})
	taxpayerRef := readJSONString(t, a.store, `SELECT reference FROM taxpayer WHERE tin = $1`, fx.TIN)
	verifyClosurePayout(t, a, taxpayerRef)
	return &j50Journey{
		t: t, a: a, fx: fx, taxpayerRef: taxpayerRef,
		today:       a.clock.Now().UTC().Format(time.DateOnly),
		futureStart: a.clock.Now().AddDate(0, 0, 10).Format(time.DateOnly),
	}
}

func (j *j50Journey) statusPath() string {
	return "/api/v1/taxpayers/" + j.fx.TIN + "/status-requests"
}

func (j *j50Journey) assertRegistered() {
	j.t.Helper()
	requireJourneyEqual(j.t, "VAT registration reference", j.fx.VAT.Reference != "", true)
	requireJourneyEqual(j.t, "VAT registration state", j.fx.VAT.State, "active")
}

func (j *j50Journey) createsPendingWork() {
	j.t.Helper()
	j.requestPendingType()
	j.openAmendment()
}

func (j *j50Journey) requestPendingType() {
	j.t.Helper()
	body := journeyBody(j.t, "request future income tax", map[string]any{
		"selections": []any{map[string]any{"type": "income_tax", "requested_start": j.futureStart}},
	})
	resp := journeyCall(j.t, j.a, "request future income tax", http.MethodPost,
		"/api/v1/taxpayers/"+j.fx.TIN+"/tax-types", testTokenApplicant1, body)
	journeyStatus(j.t, "request future income tax", resp, http.StatusOK)
	var batch typeRegistrationBatch
	journeyDecode(j.t, "request future income tax", resp, &batch)
	requireJourneyEqual(j.t, "pending type count", len(batch.Registrations), 1)
	requireJourneyEqual(j.t, "pending type", batch.Registrations[0].Type+":"+batch.Registrations[0].State, "income_tax:pending")
	j.pendingTypeRef = batch.Registrations[0].Reference
	approved := journeyCall(j.t, j.a, "approve future income tax", http.MethodPost,
		"/api/v1/taxpayers/"+j.fx.TIN+"/tax-types/"+j.pendingTypeRef+"/approve", testTokenCheckerA, mustApprove(1))
	journeyStatus(j.t, "approve future income tax", approved, http.StatusOK)
	var scheduled typeRegistration
	journeyDecode(j.t, "approve future income tax", approved, &scheduled)
	requireJourneyEqual(j.t, "scheduled type", scheduled.Type+":"+scheduled.State+":"+scheduled.EffectiveStart,
		"income_tax:approved:"+j.futureStart)
}

func (j *j50Journey) openAmendment() {
	j.t.Helper()
	profile := validIndividualProfile()
	profile["addresses"] = []any{map[string]any{
		"use": "physical", "first_line": "2 Estate Road", "locality": "Town",
		"region": "NORTH", "postal_code": "12345", "country": "HOME",
	}}
	body, err := draftBody("individual", "profile_amendment", profile)
	if err != nil {
		j.t.Fatalf("encode amendment draft: %v", err)
	}
	resp := journeyCall(j.t, j.a, "open amendment", http.MethodPost,
		"/api/v1/parties/drafts", testTokenApplicant1, body)
	journeyStatus(j.t, "open amendment", resp, http.StatusCreated)
	var draft draftResponse
	journeyDecode(j.t, "open amendment", resp, &draft)
	requireJourneyEqual(j.t, "amendment purpose", draft.Purpose, "profile_amendment")
	j.draftRef = draft.Reference
}

func (j *j50Journey) deathBody(t *testing.T, eventDate string, withEvidence bool) string {
	t.Helper()
	body := map[string]any{
		"revision": 1, "proposed_state": "deceased",
		"reason": "death confirmed", "supporting_reference": j50DeathEvidence,
		"event_date": eventDate,
	}
	if withEvidence {
		body["verification"] = map[string]any{
			"source": "documentary_evidence", "evidence_items": []string{"death_certificate"},
			"evidence_references": []string{j50DeathEvidence}, "event_date": eventDate,
		}
	}
	return journeyBody(t, "record death", body)
}

func (j *j50Journey) refusesFutureDeath() {
	j.t.Helper()
	tomorrow := j.a.clock.Now().AddDate(0, 0, 1).Format(time.DateOnly)
	resp := journeyCall(j.t, j.a, "future death", http.MethodPost,
		j.statusPath(), testTokenMakerA, j.deathBody(j.t, tomorrow, true))
	problem := journeyProblemBody(j.t, "future death", resp, http.StatusUnprocessableEntity)
	issue := requireJourneyIssue(j.t, "future death", problem, "/event_date", "future_date")
	requireJourneyTrue(j.t, "future death has detail", issue.Detail != "")
}

func (j *j50Journey) recordsDeath() {
	j.t.Helper()
	resp := journeyCall(j.t, j.a, "record death", http.MethodPost,
		j.statusPath(), testTokenMakerA, j.deathBody(j.t, j.today, true))
	journeyStatus(j.t, "record death", resp, http.StatusOK)
	var request closureRequestView
	journeyDecode(j.t, "record death", resp, &request)
	j.caseRef = request.Reference
	requireJourneyEqual(j.t, "death reference", request.Reference != "", true)
	requireJourneyEqual(j.t, "death transition", request.PreviousState+">"+request.ProposedState, "active>deceased")
	requireJourneyEqual(j.t, "death channel", request.Channel, "staff")
	requireJourneyEqual(j.t, "death maker", request.Maker, "principal-maker-a")
	requireJourneyEqual(j.t, "death decision", request.DecisionState, "pending")
	requireJourneyEqual(j.t, "death review", request.ReviewState+"/"+strconv.Itoa(request.ReviewRevision), "pending/1")
	requireJourneyEqual(j.t, "death verification", request.VerificationState, "confirmed")
	requireJourneyEqual(j.t, "death proof", request.SupportingReference, j50DeathEvidence)
	requireJourneyEqual(j.t, "death event date", request.EventDate, j.today)
	requireJourneyEqual(j.t, "death proof gaps", len(request.MissingProofs), 0)
	j.assertVerificationRead()
}

func (j *j50Journey) assertVerificationRead() {
	j.t.Helper()
	path := j.statusPath() + "/" + j.caseRef + "/verification"
	resp := journeyCall(j.t, j.a, "read death verification", http.MethodGet, path, testTokenApplicant1, "")
	journeyStatus(j.t, "read death verification", resp, http.StatusOK)
	var verification groundVerificationView
	journeyDecode(j.t, "read death verification", resp, &verification)
	requireJourneyEqual(j.t, "death verification case", verification.CaseReference+":"+verification.TIN, j.caseRef+":"+j.fx.TIN)
	requireJourneyEqual(j.t, "death verification outcome", verification.Ground+":"+verification.Outcome+":"+verification.Source,
		"death:confirmed:documentary_evidence")
	requireJourneyEqual(j.t, "death verification evidence", len(verification.EvidenceReferences), 1)
	requireJourneyEqual(j.t, "death verification reference", verification.EvidenceReferences[0], j50DeathEvidence)
	requireJourneyEqual(j.t, "death verification officer", verification.VerifiedBy, "principal-maker-a")
	requireJourneyEqual(j.t, "death verification gaps", len(verification.MissingProofs), 0)
}

func (j *j50Journey) refusesMakerApproval() {
	j.t.Helper()
	resp := journeyCall(j.t, j.a, "maker approve death", http.MethodPost,
		j.statusPath()+"/"+j.caseRef+"/approve", testTokenMakerA,
		journeyBody(j.t, "maker approve death", map[string]any{"revision": 1, "reason": "self approval"}))
	journeyProblem(j.t, "maker approve death", resp, http.StatusForbidden)
}

func (j *j50Journey) approvesDeath() {
	j.t.Helper()
	resp := journeyCall(j.t, j.a, "approve death", http.MethodPost,
		j.statusPath()+"/"+j.caseRef+"/approve", testTokenCheckerA,
		journeyBody(j.t, "approve death", map[string]any{"revision": 1, "reason": j50ApprovalNote}))
	journeyStatus(j.t, "approve death", resp, http.StatusOK)
	var view taxpayerStatusResult
	journeyDecode(j.t, "approve death", resp, &view)
	j50AssertDeceasedView(j.t, view, j.caseRef, j.today, j50DeathEvidence, j50ApprovalNote)
}

func j50AssertDeceasedView(t *testing.T, view taxpayerStatusResult, caseRef, today, evidence, note string) {
	t.Helper()
	requireJourneyEqual(t, "deceased status", view.Status, "deceased")
	requireJourneyEqual(t, "deceased archived", view.Archived, true)
	requireJourneyEqual(t, "deceased archived at", view.ArchivedAt != "", true)
	requireJourneyEqual(t, "deceased effective date", view.EffectiveDate, today)
	requireJourneyEqual(t, "deceased terminal date", view.TerminalEventDate, today)
	requireJourneyEqual(t, "deceased terminal outcome", view.TerminalOutcome, "death")
	requireJourneyEqual(t, "deceased closure evidence", view.ClosureEvidence, evidence)
	requireJourneyEqual(t, "deceased closure request", view.ClosureRequest, caseRef)
	requireJourneyEqual(t, "deceased read only", view.ReadOnly, true)
	requireJourneyTrue(t, "deceased has request", view.Request != nil)
	requireJourneyEqual(t, "deceased decision",
		view.Request.DecisionState+":"+view.Request.DecidedBy+":"+view.Request.DecisionReason,
		"approved:principal-checker-a:"+note)
	requireJourneyEqual(t, "deceased effective permissions", len(view.Permissions), 0)
}

func (j *j50Journey) readsDeceasedStatus() {
	j.t.Helper()
	for _, reader := range []struct{ name, token string }{
		{"owner", testTokenApplicant1}, {"checker", testTokenCheckerA},
	} {
		resp := journeyCall(j.t, j.a, "deceased status "+reader.name, http.MethodGet,
			"/api/v1/taxpayers/"+j.fx.TIN+"/status", reader.token, "")
		journeyStatus(j.t, "deceased status "+reader.name, resp, http.StatusOK)
		var view taxpayerStatusResult
		journeyDecode(j.t, "deceased status "+reader.name, resp, &view)
		requireJourneyEqual(j.t, "read deceased status "+reader.name,
			view.Status+":"+view.TerminalOutcome+":"+strconv.FormatBool(view.ReadOnly), "deceased:death:true")
	}
}

func (j *j50Journey) snapshot() j50State {
	j.t.Helper()
	return j50State{
		Taxpayer: readJSONString(j.t, j.a.store,
			`SELECT status || ':' || revision || ':' || COALESCE(to_char(archived_at, 'YYYY-MM-DD'), '')
			 FROM taxpayer WHERE reference = $1`, j.taxpayerRef),
		Requests: readJSONString(j.t, j.a.store,
			`SELECT COALESCE(string_agg(
			   decision_state || ':' || proposed_state || ':' || channel || ':' ||
			   review_state || '/' || review_revision || ':' || verification_state, ','
			   ORDER BY created_at, reference), '')
			 FROM taxpayer_status_request WHERE taxpayer = $1`, j.taxpayerRef),
		Types: readJSONString(j.t, j.a.store,
			`SELECT COALESCE(string_agg(
			   type || '=' || state || ':' || COALESCE(to_char(effective_end, 'YYYY-MM-DD'), ''), ','
			   ORDER BY type, reference), '')
			 FROM type_registration WHERE taxpayer = $1`, j.taxpayerRef),
		Applications: readJSONString(j.t, j.a.store,
			`SELECT COALESCE(string_agg(state, ',' ORDER BY created_at, reference), '')
			 FROM party_application WHERE party_ref = $1 AND purpose = 'profile_amendment'`, j.fx.Party),
		Identity: readJSONString(j.t, j.a.store,
			`SELECT COALESCE(string_agg(state, ',' ORDER BY state), '')
			 FROM identity_record WHERE party = $1`, j.fx.Party),
	}
}
