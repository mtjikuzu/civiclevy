package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
)

const (
	mandatesAgentsPath        = "/api/v1/taxpayers/"
	mandatesAgentsSuffix      = "/representative-agents"
	mandatesMandatesSuffix    = "/mandates"
	mandatesClientToken       = testTokenApplicant1
	mandatesRepresentative    = testTokenApplicant2
	mandatesPractitionerKind  = "tax_practitioner"
	mandatesOfficerKind       = "corporate_officer"
	mandatesPracticeNumber    = "PR-000001"
	mandatesVAT               = "vat"
	mandatesPAYE              = "paye"
	mandatesReadProfile       = "read_profile"
	mandatesRequestTaxType    = "request_tax_type"
	mandatesProposeChange     = "propose_profile_amendment"
	mandatesPracticeRefused   = "practice_check_failed"
	mandatesPolicyRefusal     = "forbidden"
	mandatesRevokeReason      = "client revoked"
	mandatesAmendedAddress    = "22 Example Street"
	mandatesPrincipalClient   = "principal-applicant-1"
	mandatesPrincipalAgent    = "principal-applicant-2"
	mandatesOfferInvalidCode  = "nope"
	mandatesInvalidActionCode = "action_not_allowed"
)

type mandatesAgent struct {
	Reference      string    `json:"reference"`
	Taxpayer       string    `json:"taxpayer"`
	TIN            string    `json:"tin"`
	Kind           string    `json:"kind"`
	PracticeNumber string    `json:"practice_number"`
	State          string    `json:"state"`
	ClientCount    int       `json:"client_count"`
	PackVersion    string    `json:"pack_version"`
	Revision       int       `json:"revision"`
	CreatedAt      time.Time `json:"created_at"`
}

type mandatesMandate struct {
	Reference               string     `json:"reference"`
	Client                  string     `json:"client"`
	ClientTIN               string     `json:"client_tin"`
	Representative          string     `json:"representative"`
	RepresentativeTIN       string     `json:"representative_tin"`
	RepresentativeAgent     string     `json:"representative_agent"`
	Kind                    string     `json:"kind"`
	LicenceReference        string     `json:"licence_reference"`
	Actions                 []string   `json:"actions"`
	TaxTypes                []string   `json:"tax_types"`
	ValidFrom               string     `json:"valid_from"`
	ValidUntil              string     `json:"valid_until"`
	State                   string     `json:"state"`
	EffectiveState          string     `json:"effective_state"`
	IneffectiveReason       string     `json:"ineffective_reason"`
	RepresentativeRoleState string     `json:"representative_role_state"`
	EffectiveStart          string     `json:"effective_start"`
	GrantedBy               string     `json:"granted_by"`
	GrantedAt               time.Time  `json:"granted_at"`
	AcceptedBy              string     `json:"accepted_by"`
	AcceptedAt              *time.Time `json:"accepted_at"`
	EndedBy                 string     `json:"ended_by"`
	EndedAt                 *time.Time `json:"ended_at"`
	EndReason               string     `json:"end_reason"`
	PackVersion             string     `json:"pack_version"`
	Revision                int        `json:"revision"`
	CreatedAt               time.Time  `json:"created_at"`
}

type mandatesDelegation struct {
	Mandate string   `json:"mandate"`
	TIN     string   `json:"tin"`
	Action  string   `json:"action"`
	Types   []string `json:"tax_types"`
}

type mandatesReceipt struct {
	Scope      mandatesDelegation `json:"delegation"`
	References []string           `json:"references"`
}

type mandatesRegistration struct {
	Reference      string `json:"reference"`
	Taxpayer       string `json:"taxpayer"`
	Type           string `json:"type"`
	State          string `json:"state"`
	RequestedStart string `json:"requested_start"`
	Requester      string `json:"requester"`
	Voluntary      bool   `json:"voluntary"`
	Revision       int    `json:"revision"`
}

type mandatesApplication struct {
	Reference          string   `json:"reference"`
	Kind               string   `json:"kind"`
	Purpose            string   `json:"purpose"`
	State              string   `json:"state"`
	Revision           int      `json:"revision"`
	PriorPartyRevision int      `json:"prior_party_revision"`
	Owner              string   `json:"owner"`
	Maker              string   `json:"maker"`
	Party              string   `json:"party"`
	Source             string   `json:"source"`
	Contributors       []string `json:"contributors"`
	Holds              []string `json:"holds"`
}

type mandatesProfileView struct {
	Party    string `json:"party"`
	Revision int    `json:"revision"`
	Taxpayer struct {
		TIN    string `json:"tin"`
		Status string `json:"status"`
	} `json:"taxpayer"`
	Profile struct {
		BankReference string `json:"bank_reference"`
		Addresses     []struct {
			FirstLine string `json:"first_line"`
		} `json:"addresses"`
	} `json:"profile"`
}

type mandatesState struct {
	Agent            string
	Mandate          string
	Registrations    string
	Drafts           string
	TypeAttribution  int64
	DraftAttribution int64
}

type mandatesJourney struct {
	app            *app
	today          string
	until          string
	client         approvedTaxpayer
	representative approvedTaxpayer
	clientTaxpayer string
	repTaxpayer    string
	agent          mandatesAgent
	mandate        mandatesMandate
	taxReference   string
	draftReference string
}

type mandatesStep struct {
	name string
	act  func(*testing.T)
	want mandatesState
}

func mandatesText(t *testing.T, a *app, query string, args ...any) string {
	t.Helper()
	return readJSONString(t, a.store, query, args...)
}

func mandatesCount(t *testing.T, a *app, query string, args ...any) int64 {
	t.Helper()
	return readJSONCount(t, a.store, query, args...)
}

func mandatesProblem(t *testing.T, step string, resp httpResult, want int) api.Problem {
	t.Helper()
	journeyProblem(t, step, resp, want)
	var problem api.Problem
	journeyDecode(t, step, resp, &problem)
	if problem.Detail == "" {
		t.Fatalf("%s: problem has no detail: %+v", step, problem)
	}
	return problem
}

func mandatesRequireIssue(t *testing.T, step string, resp httpResult, wantStatus int, pointer, reason string) {
	t.Helper()
	problem := mandatesProblem(t, step, resp, wantStatus)
	for _, issue := range problem.Errors {
		if issue.Pointer == pointer && issue.Reason == reason && issue.Detail != "" {
			return
		}
	}
	t.Fatalf("%s: problem errors = %+v, want %s reason %s with detail", step, problem.Errors, pointer, reason)
}

func mandatesTaxpayerByTIN(t *testing.T, a *app, tin string) string {
	t.Helper()
	return mandatesText(t, a, `SELECT reference FROM taxpayer WHERE tin = $1`, tin)
}

func mandatesRepresentativeProfile() map[string]any {
	profile := validIndividualProfile()
	profile["addresses"] = []any{map[string]any{
		"use": "physical", "first_line": "2 Corrected St", "locality": "Town",
		"region": "NORTH", "postal_code": "12345", "country": "HOME",
	}}
	profile["contact"] = map[string]any{"email": "ada@example.test", "phone": "+19876543"}
	profile["bank_reference"] = "BANKU1234567"
	return profile
}

func newMandatesJourney(t *testing.T, label string) *mandatesJourney {
	t.Helper()
	a := startApp(t, newTestDatabase(t, label).url)
	j := &mandatesJourney{app: a}
	now := a.clock.Now().UTC()
	j.today = now.Format(time.DateOnly)
	j.until = now.AddDate(0, 0, 30).Format(time.DateOnly)
	j.client = registerAndApproveTaxpayer(t, a, registrationSetup{
		Kind: "organisation", Applicant: mandatesClientToken,
	})
	j.representative = registerAndApproveTaxpayer(t, a, registrationSetup{
		Applicant: mandatesRepresentative, Profile: mandatesRepresentativeProfile(),
	})
	j.clientTaxpayer = mandatesTaxpayerByTIN(t, a, j.client.TIN)
	j.repTaxpayer = mandatesTaxpayerByTIN(t, a, j.representative.TIN)
	return j
}

func (j *mandatesJourney) agentsPath() string {
	return mandatesAgentsPath + j.representative.TIN + mandatesAgentsSuffix
}

func (j *mandatesJourney) mandatesPath() string {
	return mandatesAgentsPath + j.client.TIN + mandatesMandatesSuffix
}

func (j *mandatesJourney) mandatePath() string {
	return j.mandatesPath() + "/" + j.mandate.Reference
}

func (j *mandatesJourney) snapshot(t *testing.T) mandatesState {
	t.Helper()
	return mandatesState{
		Agent: mandatesText(t, j.app,
			`SELECT COALESCE(string_agg(kind || ':' || state || ':' || revision::text, ','), '')
			 FROM representative_agent WHERE taxpayer = $1`, j.repTaxpayer),
		Mandate: mandatesText(t, j.app,
			`SELECT COALESCE(string_agg(kind || ':' || state || ':' || revision::text || ':' ||
			 array_to_string(actions, '+') || ':' || array_to_string(tax_types, '+'), ','), '')
			 FROM representative_mandate WHERE client = $1`, j.clientTaxpayer),
		Registrations: mandatesText(t, j.app,
			`SELECT COALESCE(string_agg(type || ':' || state || ':' || revision::text, ','), '')
			 FROM type_registration WHERE taxpayer = $1`, j.clientTaxpayer),
		Drafts: mandatesText(t, j.app,
			`SELECT COALESCE(string_agg(state || ':' || owner || ':' || maker, ','), '')
			 FROM party_application WHERE party_ref = $1 AND purpose = 'profile_amendment'`, j.client.Party),
		TypeAttribution: mandatesCount(t, j.app,
			`SELECT count(*) FROM type_registration_contributor c
			 JOIN type_registration t ON t.reference = c.registration
			 WHERE t.taxpayer = $1 AND c.principal = $2`, j.clientTaxpayer, mandatesPrincipalAgent),
		DraftAttribution: mandatesCount(t, j.app,
			`SELECT count(*) FROM party_application_contributor c
			 JOIN party_application a ON a.reference = c.application
			 WHERE a.party_ref = $1 AND c.principal = $2`, j.client.Party, mandatesPrincipalAgent),
	}
}

func mandatesRunSteps(t *testing.T, snapshot func(*testing.T) mandatesState, steps []mandatesStep) {
	t.Helper()
	for _, step := range steps {
		t.Logf("%s", step.name)
		step.act(t)
		if got := snapshot(t); got != step.want {
			t.Fatalf("%s: durable state = %+v, want %+v", step.name, got, step.want)
		}
	}
}

func (j *mandatesJourney) refusePracticeCheck(t *testing.T) {
	t.Helper()
	body := journeyBody(t, "practice check", map[string]any{
		"kind": mandatesPractitionerKind, "practice_number": mandatesPracticeNumber,
	})
	resp := journeyCall(t, j.app, "practice check", http.MethodPost, j.agentsPath(),
		mandatesRepresentative, body)
	mandatesRequireIssue(t, "practice check", resp, http.StatusUnprocessableEntity,
		"/practice_number", mandatesPracticeRefused)
}

func (j *mandatesJourney) registerAgent(t *testing.T) {
	t.Helper()
	body := journeyBody(t, "register agent", map[string]any{"kind": mandatesOfficerKind})
	resp := journeyCall(t, j.app, "register agent", http.MethodPost, j.agentsPath(),
		mandatesRepresentative, body)
	journeyStatus(t, "register agent", resp, http.StatusOK)
	var agent mandatesAgent
	journeyDecode(t, "register agent", resp, &agent)
	if agent.Reference == "" || agent.Taxpayer != j.repTaxpayer || agent.TIN != j.representative.TIN ||
		agent.Kind != mandatesOfficerKind || agent.PracticeNumber != "" || agent.State != "verified" ||
		agent.ClientCount != 0 || agent.PackVersion == "" || agent.Revision != 1 ||
		!agent.CreatedAt.Equal(testInstant) {
		t.Fatalf("registered agent = %+v", agent)
	}
	j.agent = agent
	if got := mandatesText(t, j.app,
		`SELECT kind || ':' || state || ':' || practice_number FROM representative_agent WHERE reference = $1`,
		agent.Reference); got != mandatesOfficerKind+":verified:" {
		t.Fatalf("stored agent = %q", got)
	}
	if got := mandatesCount(t, j.app,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'representative_registered'`,
		agent.Reference); got != 1 {
		t.Fatalf("representative registered history rows = %d, want 1", got)
	}
}

func (j *mandatesJourney) refuseInvalidOffer(t *testing.T) {
	t.Helper()
	body := journeyBody(t, "invalid offer", map[string]any{
		"representative": j.agent.Reference,
		"actions":        []string{mandatesOfferInvalidCode},
		"tax_types":      []string{mandatesVAT},
		"valid_from":     j.today,
		"valid_until":    j.until,
	})
	resp := journeyCall(t, j.app, "invalid offer", http.MethodPost, j.mandatesPath(),
		mandatesClientToken, body)
	mandatesRequireIssue(t, "invalid offer", resp, http.StatusUnprocessableEntity,
		"/actions", mandatesInvalidActionCode)
}

func (j *mandatesJourney) offerMandate(t *testing.T) {
	t.Helper()
	body := journeyBody(t, "offer mandate", map[string]any{
		"representative": j.agent.Reference,
		"actions":        []string{mandatesReadProfile, mandatesRequestTaxType, mandatesProposeChange},
		"tax_types":      []string{mandatesVAT},
		"valid_from":     j.today,
		"valid_until":    j.until,
	})
	resp := journeyCall(t, j.app, "offer mandate", http.MethodPost, j.mandatesPath(),
		mandatesClientToken, body)
	journeyStatus(t, "offer mandate", resp, http.StatusOK)
	var mandate mandatesMandate
	journeyDecode(t, "offer mandate", resp, &mandate)
	if mandate.Reference == "" || mandate.Client != j.clientTaxpayer ||
		mandate.ClientTIN != j.client.TIN || mandate.Representative != j.repTaxpayer ||
		mandate.RepresentativeTIN != j.representative.TIN ||
		mandate.RepresentativeRoleState != "verified" ||
		mandate.RepresentativeAgent != j.agent.Reference || mandate.Kind != mandatesOfficerKind ||
		mandate.LicenceReference != "" || strings.Join(mandate.Actions, ",") !=
		mandatesReadProfile+","+mandatesRequestTaxType+","+mandatesProposeChange ||
		strings.Join(mandate.TaxTypes, ",") != mandatesVAT ||
		mandate.ValidFrom != j.today || mandate.ValidUntil != j.until ||
		mandate.State != "offered" || mandate.EffectiveState != "offered" ||
		mandate.GrantedBy != mandatesPrincipalClient || !mandate.GrantedAt.Equal(testInstant) ||
		mandate.Revision != 1 || !mandate.CreatedAt.Equal(testInstant) {
		t.Fatalf("offered mandate = %+v", mandate)
	}
	j.mandate = mandate
	if got := mandatesText(t, j.app,
		`SELECT kind || ':' || state || ':' || valid_from::text || ':' || valid_until::text
		 FROM representative_mandate WHERE reference = $1`, mandate.Reference); got !=
		mandatesOfficerKind+":offered:"+j.today+":"+j.until {
		t.Fatalf("stored offered mandate = %q", got)
	}
	read := journeyCall(t, j.app, "read offered mandate", http.MethodGet, j.mandatePath(),
		mandatesClientToken, "")
	journeyStatus(t, "read offered mandate", read, http.StatusOK)
	var clientView mandatesMandate
	journeyDecode(t, "read offered mandate", read, &clientView)
	if clientView.Reference != mandate.Reference || clientView.State != "offered" ||
		clientView.EffectiveState != "offered" || clientView.Revision != 1 ||
		strings.Join(clientView.Actions, ",") != strings.Join(mandate.Actions, ",") ||
		strings.Join(clientView.TaxTypes, ",") != mandatesVAT {
		t.Fatalf("client mandate view = %+v", clientView)
	}
}

func (j *mandatesJourney) acceptMandate(t *testing.T) {
	t.Helper()
	resp := journeyCall(t, j.app, "accept mandate", http.MethodPost,
		j.mandatePath()+"/accept", mandatesRepresentative, "{}")
	journeyStatus(t, "accept mandate", resp, http.StatusOK)
	var accepted mandatesMandate
	journeyDecode(t, "accept mandate", resp, &accepted)
	if accepted.State != "accepted" || accepted.EffectiveState != "accepted" ||
		accepted.EffectiveStart != j.today || accepted.AcceptedBy != mandatesPrincipalAgent ||
		accepted.AcceptedAt == nil || !accepted.AcceptedAt.Equal(testInstant) ||
		accepted.Revision != 2 || accepted.EndedBy != "" || accepted.EndedAt != nil ||
		strings.Join(accepted.TaxTypes, ",") != mandatesVAT {
		t.Fatalf("accepted mandate = %+v", accepted)
	}
	if got := mandatesCount(t, j.app,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'mandate_accepted'`,
		accepted.Reference); got != 1 {
		t.Fatalf("mandate accepted history rows = %d, want 1", got)
	}
	j.mandate = accepted
}

func (j *mandatesJourney) agentReadsVat(t *testing.T) {
	t.Helper()
	resp := journeyCall(t, j.app, "representative reads VAT", http.MethodGet,
		j.mandatePath()+"/tax-types/"+mandatesVAT, mandatesRepresentative, "")
	journeyStatus(t, "representative reads VAT", resp, http.StatusOK)
	var regs []mandatesRegistration
	journeyDecode(t, "representative reads VAT", resp, &regs)
	if len(regs) != 0 {
		t.Fatalf("client VAT before request = %+v, want none", regs)
	}
	if got := mandatesCount(t, j.app,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2
		 AND actor = $3 AND metadata->>'client' = $4 AND metadata->>'on_behalf_party' = $5
		 AND metadata->>'mandate' = $6`,
		j.mandate.Reference, mandatesReadProfile, mandatesPrincipalAgent,
		j.clientTaxpayer, j.client.Party, j.mandate.Reference); got != 1 {
		t.Fatalf("attributed mandate read rows = %d, want 1", got)
	}
}

func (j *mandatesJourney) agentRequestsVAT(t *testing.T) {
	t.Helper()
	body := journeyBody(t, "representative requests VAT", map[string]any{
		"selections": []any{map[string]any{
			"type": mandatesVAT, "requested_start": j.today, "voluntary": true,
		}},
	})
	resp := journeyCall(t, j.app, "representative requests VAT", http.MethodPost,
		j.mandatePath()+"/tax-types", mandatesRepresentative, body)
	journeyStatus(t, "representative requests VAT", resp, http.StatusOK)
	var receipt mandatesReceipt
	journeyDecode(t, "representative requests VAT", resp, &receipt)
	if receipt.Scope.Mandate != j.mandate.Reference || receipt.Scope.TIN != j.client.TIN ||
		receipt.Scope.Action != mandatesRequestTaxType ||
		strings.Join(receipt.Scope.Types, ",") != mandatesVAT || len(receipt.References) != 1 ||
		receipt.References[0] == "" {
		t.Fatalf("representative VAT receipt = %+v", receipt)
	}
	j.taxReference = receipt.References[0]
	read := journeyCall(t, j.app, "representative reads requested VAT", http.MethodGet,
		j.mandatePath()+"/tax-types/"+mandatesVAT, mandatesRepresentative, "")
	journeyStatus(t, "representative reads requested VAT", read, http.StatusOK)
	var regs []mandatesRegistration
	journeyDecode(t, "representative reads requested VAT", read, &regs)
	if len(regs) != 1 || regs[0].Reference != j.taxReference ||
		regs[0].Taxpayer != j.clientTaxpayer || regs[0].Type != mandatesVAT ||
		regs[0].State != "pending" || regs[0].RequestedStart != j.today ||
		regs[0].Requester != mandatesPrincipalAgent || !regs[0].Voluntary || regs[0].Revision != 1 {
		t.Fatalf("delegated VAT read = %+v", regs)
	}
	if got := mandatesText(t, j.app,
		`SELECT state || ':' || requester || ':' || requested_start::text || ':' ||
		 COALESCE(voluntary::text, '') FROM type_registration WHERE reference = $1`,
		j.taxReference); got != "pending:"+mandatesPrincipalAgent+":"+j.today+":true" {
		t.Fatalf("stored delegated VAT = %q", got)
	}
	if mandatesCount(t, j.app,
		`SELECT count(*) FROM history_record WHERE target = $1 AND actor = $2
		 AND metadata->>'mandate' = $3`, j.taxReference, mandatesPrincipalAgent, j.mandate.Reference) < 1 {
		t.Fatal("delegated VAT request history lost its mandate attribution")
	}
}

func (j *mandatesJourney) approveRequestedVAT(t *testing.T) {
	t.Helper()
	resp := journeyCall(t, j.app, "approve requested VAT", http.MethodPost,
		"/api/v1/taxpayers/"+j.client.TIN+"/tax-types/"+j.taxReference+"/approve",
		testTokenCheckerA, mustApprove(1))
	journeyStatus(t, "approve requested VAT", resp, http.StatusOK)
	var approved mandatesRegistration
	journeyDecode(t, "approve requested VAT", resp, &approved)
	if approved.Reference != j.taxReference || approved.Taxpayer != j.clientTaxpayer ||
		approved.Type != mandatesVAT || approved.State != "active" || approved.Revision != 1 {
		t.Fatalf("approved VAT = %+v", approved)
	}
	if got := mandatesText(t, j.app,
		`SELECT state || ':' || requester FROM type_registration WHERE reference = $1`,
		j.taxReference); got != "active:"+mandatesPrincipalAgent {
		t.Fatalf("stored approved VAT = %q", got)
	}
}

func (j *mandatesJourney) refuseOutOfScopeAction(t *testing.T) {
	t.Helper()
	resp := journeyCall(t, j.app, "out-of-scope history read", http.MethodGet,
		j.mandatePath()+"/tax-types/"+mandatesVAT+"/history", mandatesRepresentative, "")
	problem := mandatesProblem(t, "out-of-scope history read", resp, http.StatusForbidden)
	if problem.Title != http.StatusText(http.StatusForbidden) {
		t.Fatalf("out-of-scope history problem = %+v", problem)
	}
	if got := mandatesText(t, j.app,
		`SELECT COALESCE(string_agg(action, ','), '') FROM history_record
		 WHERE target = $1 AND actor = $2 AND action = 'read_history'`,
		j.mandate.Reference, mandatesPrincipalAgent); got != "" {
		t.Fatalf("out-of-scope history recorded delegated rows %q", got)
	}
}

func (j *mandatesJourney) refuseOutOfScopeTaxType(t *testing.T) {
	t.Helper()
	body := journeyBody(t, "out-of-scope PAYE request", map[string]any{
		"selections": []any{map[string]any{"type": mandatesPAYE, "requested_start": j.today}},
	})
	resp := journeyCall(t, j.app, "out-of-scope PAYE request", http.MethodPost,
		j.mandatePath()+"/tax-types", mandatesRepresentative, body)
	problem := mandatesProblem(t, "out-of-scope PAYE request", resp, http.StatusForbidden)
	if problem.Title != http.StatusText(http.StatusForbidden) {
		t.Fatalf("out-of-scope PAYE problem = %+v", problem)
	}
	if got := mandatesCount(t, j.app,
		`SELECT count(*) FROM type_registration WHERE taxpayer = $1 AND type = $2`,
		j.clientTaxpayer, mandatesPAYE); got != 0 {
		t.Fatalf("out-of-scope PAYE registrations = %d, want 0", got)
	}
}

func mandatesProposalProfile() map[string]any {
	profile := validOrganisationProfile()
	delete(profile, "bank_reference")
	profile["addresses"] = []any{map[string]any{
		"use": "physical", "first_line": mandatesAmendedAddress, "locality": "Town",
		"region": "NORTH", "postal_code": "12345", "country": "HOME",
	}}
	return profile
}

func (j *mandatesJourney) refuseBankProposal(t *testing.T) {
	t.Helper()
	profile := mandatesProposalProfile()
	profile["bank_reference"] = "BANKCHANGE123"
	body := journeyBody(t, "bank proposal", map[string]any{
		"profile": profile, "prior_party_revision": 1,
	})
	resp := journeyCall(t, j.app, "bank proposal", http.MethodPost,
		j.mandatePath()+"/profile-amendments", mandatesRepresentative, body)
	problem := mandatesProblem(t, "bank proposal", resp, http.StatusForbidden)
	if problem.Title != http.StatusText(http.StatusForbidden) {
		t.Fatalf("bank proposal problem = %+v", problem)
	}
	if got := mandatesCount(t, j.app,
		`SELECT count(*) FROM party_application WHERE party_ref = $1 AND purpose = 'profile_amendment'`,
		j.client.Party); got != 0 {
		t.Fatalf("drafts after refused bank proposal = %d, want 0", got)
	}
}

func (j *mandatesJourney) proposeAmendment(t *testing.T) {
	t.Helper()
	body := journeyBody(t, "propose profile change", map[string]any{
		"profile": mandatesProposalProfile(), "prior_party_revision": 1,
	})
	resp := journeyCall(t, j.app, "propose profile change", http.MethodPost,
		j.mandatePath()+"/profile-amendments", mandatesRepresentative, body)
	journeyStatus(t, "propose profile change", resp, http.StatusOK)
	var receipt mandatesReceipt
	journeyDecode(t, "propose profile change", resp, &receipt)
	if receipt.Scope.Mandate != j.mandate.Reference || receipt.Scope.TIN != j.client.TIN ||
		receipt.Scope.Action != mandatesProposeChange || len(receipt.References) != 1 ||
		receipt.References[0] == "" {
		t.Fatalf("delegated amendment receipt = %+v", receipt)
	}
	j.draftReference = receipt.References[0]
	amendment := journeyCall(t, j.app, "read delegated amendment", http.MethodGet,
		"/api/v1/registrations/"+j.draftReference, mandatesClientToken, "")
	journeyStatus(t, "read delegated amendment", amendment, http.StatusOK)
	var application mandatesApplication
	journeyDecode(t, "read delegated amendment", amendment, &application)
	if application.Reference != j.draftReference || application.Kind != "organisation" ||
		application.Purpose != "profile_amendment" || application.State != "completed" ||
		application.Owner != mandatesPrincipalClient ||
		application.Maker != mandatesPrincipalAgent || application.Party != j.client.Party ||
		application.PriorPartyRevision != 1 || application.Source != "self_service" {
		t.Fatalf("delegated amendment application = %+v", application)
	}
	if mandatesText(t, j.app,
		`SELECT COALESCE(string_agg(action, ',' ORDER BY id), '') FROM history_record
		 WHERE target = $1 AND actor = $2 AND metadata->>'mandate' = $3`, j.draftReference, mandatesPrincipalAgent, j.mandate.Reference) == "" {
		t.Fatal("delegated amendment history lost its mandate attribution")
	}
	view := journeyCall(t, j.app, "client profile after delegated change", http.MethodGet,
		"/api/v1/profile", mandatesClientToken, "")
	journeyStatus(t, "client profile after delegated change", view, http.StatusOK)
	var profile mandatesProfileView
	journeyDecode(t, "client profile after delegated change", view, &profile)
	if profile.Revision != 2 || len(profile.Profile.Addresses) != 1 ||
		profile.Profile.Addresses[0].FirstLine != mandatesAmendedAddress ||
		profile.Profile.BankReference != "BANK00000003" {
		t.Fatalf("client profile after delegated change = %+v", profile)
	}
}

func (j *mandatesJourney) refuseRevokeWithoutReason(t *testing.T) {
	t.Helper()
	body := journeyBody(t, "revoke without reason", map[string]any{"revision": 2})
	resp := journeyCall(t, j.app, "revoke without reason", http.MethodPost,
		j.mandatePath()+"/revoke", mandatesClientToken, body)
	mandatesRequireIssue(t, "revoke without reason", resp, http.StatusUnprocessableEntity,
		"/reason", "missing")
}

func (j *mandatesJourney) revokeMandate(t *testing.T) {
	t.Helper()
	body := journeyBody(t, "revoke mandate", map[string]any{
		"revision": 2, "reason": mandatesRevokeReason,
	})
	resp := journeyCall(t, j.app, "revoke mandate", http.MethodPost,
		j.mandatePath()+"/revoke", mandatesClientToken, body)
	journeyStatus(t, "revoke mandate", resp, http.StatusOK)
	var revoked mandatesMandate
	journeyDecode(t, "revoke mandate", resp, &revoked)
	if revoked.State != "revoked" || revoked.EffectiveState != "revoked" ||
		revoked.Revision != 3 || revoked.EndedBy != mandatesPrincipalClient ||
		revoked.EndedAt == nil || !revoked.EndedAt.Equal(testInstant) ||
		revoked.EndReason != mandatesRevokeReason ||
		revoked.AcceptedBy != mandatesPrincipalAgent {
		t.Fatalf("revoked mandate = %+v", revoked)
	}
	j.mandate = revoked
	if got := mandatesText(t, j.app,
		`SELECT state || ':' || revision::text || ':' || ended_by || ':' || end_reason
		 FROM representative_mandate WHERE reference = $1`, revoked.Reference); got !=
		"revoked:3:"+mandatesPrincipalClient+":"+mandatesRevokeReason {
		t.Fatalf("stored revoked mandate = %q", got)
	}
	read := journeyCall(t, j.app, "read revoked mandate", http.MethodGet, j.mandatePath(),
		mandatesClientToken, "")
	journeyStatus(t, "read revoked mandate", read, http.StatusOK)
	var view mandatesMandate
	journeyDecode(t, "read revoked mandate", read, &view)
	if view.State != "revoked" || view.EffectiveState != "revoked" ||
		view.Revision != 3 || view.EndReason != mandatesRevokeReason {
		t.Fatalf("revoked mandate view = %+v", view)
	}
}

func (j *mandatesJourney) accessEndsAfterRevocation(t *testing.T) {
	t.Helper()
	read := journeyCall(t, j.app, "revoked delegated read", http.MethodGet,
		j.mandatePath()+"/tax-types/"+mandatesVAT, mandatesRepresentative, "")
	mandatesProblem(t, "revoked delegated read", read, http.StatusForbidden)
	body := journeyBody(t, "revoked delegated request", map[string]any{
		"selections": []any{map[string]any{
			"type": mandatesVAT, "requested_start": j.today, "voluntary": true,
		}},
	})
	write := journeyCall(t, j.app, "revoked delegated request", http.MethodPost,
		j.mandatePath()+"/tax-types", mandatesRepresentative, body)
	mandatesProblem(t, "revoked delegated request", write, http.StatusForbidden)
	proposal := journeyCall(t, j.app, "revoked delegated amendment", http.MethodPost,
		j.mandatePath()+"/profile-amendments", mandatesRepresentative,
		journeyBody(t, "revoked delegated amendment", map[string]any{
			"profile": mandatesProposalProfile(), "prior_party_revision": 1,
		}))
	mandatesProblem(t, "revoked delegated amendment", proposal, http.StatusForbidden)
}

func TestJ43RepresentativesAndMandatesThroughProductionRoutes(t *testing.T) {
	t.Parallel()
	j := newMandatesJourney(t, "j43mandates")
	base := mandatesState{}
	registered := mandatesState{Agent: mandatesOfficerKind + ":verified:1"}
	scope := mandatesReadProfile + "+" + mandatesRequestTaxType + "+" + mandatesProposeChange
	offered := registered
	offered.Mandate = mandatesOfficerKind + ":offered:1:" + scope + ":" + mandatesVAT
	accepted := offered
	accepted.Mandate = mandatesOfficerKind + ":accepted:2:" + scope + ":" + mandatesVAT
	requested := accepted
	requested.Registrations = mandatesVAT + ":pending:1"
	requested.TypeAttribution = 1
	steps := []mandatesStep{
		{name: "a licensed practitioner with an unverified practice number is refused and creates no role",
			act: j.refusePracticeCheck, want: base},
		{name: "a corporate officer registers as the representative agent",
			act: j.registerAgent, want: registered},
		{name: "an offer with an action outside the pack is refused and creates no mandate",
			act: j.refuseInvalidOffer, want: registered},
		{name: "the client offers a scoped mandate to the representative", act: j.offerMandate, want: offered},
		{name: "the representative accepts the offer", act: j.acceptMandate, want: accepted},
		{name: "the representative reads the client's VAT state within scope",
			act: j.agentReadsVat, want: accepted},
		{name: "the representative requests VAT for the client and receives a receipt",
			act: j.agentRequestsVAT, want: requested},
		{name: "an action outside the mandate is refused and leaves no history",
			act: j.refuseOutOfScopeAction, want: requested},
		{name: "a tax type outside the mandate is refused and registers nothing",
			act: j.refuseOutOfScopeTaxType, want: requested},
		{name: "an independent checker approves the requested VAT", act: j.approveRequestedVAT,
			want: mandatesState{
				Agent: registered.Agent, Mandate: accepted.Mandate,
				Registrations: mandatesVAT + ":active:1", TypeAttribution: 1,
			}},
		{name: "a proposal that changes the bank reference is refused and leaves no draft",
			act: j.refuseBankProposal, want: mandatesState{
				Agent: registered.Agent, Mandate: accepted.Mandate,
				Registrations: mandatesVAT + ":active:1", TypeAttribution: 1,
			}},
		{name: "the representative proposes a profile change within scope",
			act: j.proposeAmendment, want: mandatesState{
				Agent: registered.Agent, Mandate: accepted.Mandate,
				Registrations: mandatesVAT + ":active:1", Drafts: "completed:" + mandatesPrincipalClient + ":" + mandatesPrincipalAgent,
				TypeAttribution: 1, DraftAttribution: 1,
			}},
		{name: "the client cannot revoke without a reason and the mandate stays accepted",
			act: j.refuseRevokeWithoutReason, want: mandatesState{
				Agent: registered.Agent, Mandate: accepted.Mandate,
				Registrations: mandatesVAT + ":active:1", Drafts: "completed:" + mandatesPrincipalClient + ":" + mandatesPrincipalAgent,
				TypeAttribution: 1, DraftAttribution: 1,
			}},
		{name: "the client revokes the mandate", act: j.revokeMandate, want: mandatesState{
			Agent: registered.Agent, Mandate: mandatesOfficerKind + ":revoked:3:" + scope + ":" + mandatesVAT,
			Registrations: mandatesVAT + ":active:1", Drafts: "completed:" + mandatesPrincipalClient + ":" + mandatesPrincipalAgent,
			TypeAttribution: 1, DraftAttribution: 1,
		}},
		{name: "the representative loses every delegated route after revocation",
			act: j.accessEndsAfterRevocation, want: mandatesState{
				Agent: registered.Agent, Mandate: mandatesOfficerKind + ":revoked:3:" + scope + ":" + mandatesVAT,
				Registrations: mandatesVAT + ":active:1", Drafts: "completed:" + mandatesPrincipalClient + ":" + mandatesPrincipalAgent,
				TypeAttribution: 1, DraftAttribution: 1,
			}},
	}
	mandatesRunSteps(t, j.snapshot, steps)
}

func writePracticeRecord(t *testing.T, dir, kind, number string, verified bool) {
	t.Helper()
	kindDir := filepath.Join(dir, kind)
	if err := os.MkdirAll(kindDir, 0o700); err != nil {
		t.Fatalf("create practice register directory for %s: %v", kind, err)
	}
	data, err := json.Marshal(map[string]any{
		"kind": kind, "practice_number": number, "verified": verified,
	})
	if err != nil {
		t.Fatalf("encode practice record %s %s: %v", kind, number, err)
	}
	if err := os.WriteFile(filepath.Join(kindDir, number+".json"), data, 0o600); err != nil {
		t.Fatalf("write practice record %s %s: %v", kind, number, err)
	}
}

// TestJ43LicensedTaxPractitionerRegistersAndActsUnderMandate proves the
// successful licensed practitioner path on the production build. The local
// practice register is the configured source CIVICLEVY_PRACTICE_DIR, matching
// the other trusted local register adapters.
func TestJ43LicensedTaxPractitionerRegistersAndActsUnderMandate(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writePracticeRecord(t, dir, mandatesPractitionerKind, mandatesPracticeNumber, true)
	a := startAppWithEnvironment(t, newTestDatabase(t, "j43licensed").url, nil, false,
		map[string]string{"CIVICLEVY_PRACTICE_DIR": dir})
	client := registerAndApproveTaxpayer(t, a, registrationSetup{
		Kind: "organisation", Applicant: mandatesClientToken,
	})
	representative := registerAndApproveTaxpayer(t, a, registrationSetup{
		Applicant: mandatesRepresentative, Profile: mandatesRepresentativeProfile(),
	})
	clientTaxpayer := mandatesTaxpayerByTIN(t, a, client.TIN)
	repTaxpayer := mandatesTaxpayerByTIN(t, a, representative.TIN)
	now := a.clock.Now().UTC()
	today := now.Format(time.DateOnly)
	until := now.AddDate(0, 0, 30).Format(time.DateOnly)
	agentsPath := mandatesAgentsPath + representative.TIN + mandatesAgentsSuffix
	mandatesPath := mandatesAgentsPath + client.TIN + mandatesMandatesSuffix

	registered := journeyCall(t, a, "register licensed practitioner", http.MethodPost,
		agentsPath, mandatesRepresentative, journeyBody(t, "register licensed practitioner",
			map[string]any{
				"kind": mandatesPractitionerKind, "practice_number": mandatesPracticeNumber,
			}))
	journeyStatus(t, "register licensed practitioner", registered, http.StatusOK)
	var agent mandatesAgent
	journeyDecode(t, "register licensed practitioner", registered, &agent)
	if agent.Reference == "" || agent.Taxpayer != repTaxpayer || agent.TIN != representative.TIN ||
		agent.Kind != mandatesPractitionerKind || agent.PracticeNumber != mandatesPracticeNumber ||
		agent.State != "verified" || agent.ClientCount != 0 || agent.PackVersion == "" ||
		agent.Revision != 1 || !agent.CreatedAt.Equal(testInstant) {
		t.Fatalf("registered licensed practitioner = %+v", agent)
	}
	if got := mandatesText(t, a,
		`SELECT kind || ':' || state || ':' || practice_number FROM representative_agent WHERE reference = $1`,
		agent.Reference); got != mandatesPractitionerKind+":verified:"+mandatesPracticeNumber {
		t.Fatalf("stored licensed practitioner = %q", got)
	}

	offered := journeyCall(t, a, "offer mandate to practitioner", http.MethodPost,
		mandatesPath, mandatesClientToken, journeyBody(t, "offer mandate to practitioner",
			map[string]any{
				"representative": agent.Reference,
				"actions":        []string{mandatesReadProfile, mandatesRequestTaxType},
				"tax_types":      []string{mandatesVAT},
				"valid_from":     today,
				"valid_until":    until,
			}))
	journeyStatus(t, "offer mandate to practitioner", offered, http.StatusOK)
	var mandate mandatesMandate
	journeyDecode(t, "offer mandate to practitioner", offered, &mandate)
	if mandate.Reference == "" || mandate.Client != clientTaxpayer ||
		mandate.Representative != repTaxpayer ||
		mandate.RepresentativeAgent != agent.Reference ||
		mandate.Kind != mandatesPractitionerKind ||
		mandate.LicenceReference != mandatesPracticeNumber ||
		mandate.State != "offered" || mandate.EffectiveState != "offered" ||
		mandate.RepresentativeRoleState != "verified" || mandate.Revision != 1 ||
		strings.Join(mandate.Actions, ",") != mandatesReadProfile+","+mandatesRequestTaxType ||
		strings.Join(mandate.TaxTypes, ",") != mandatesVAT {
		t.Fatalf("offered practitioner mandate = %+v", mandate)
	}

	mandatePath := mandatesPath + "/" + mandate.Reference
	accepted := journeyCall(t, a, "practitioner accepts mandate", http.MethodPost,
		mandatePath+"/accept", mandatesRepresentative, "{}")
	journeyStatus(t, "practitioner accepts mandate", accepted, http.StatusOK)
	var acceptedMandate mandatesMandate
	journeyDecode(t, "practitioner accepts mandate", accepted, &acceptedMandate)
	if acceptedMandate.State != "accepted" || acceptedMandate.EffectiveState != "accepted" ||
		acceptedMandate.EffectiveStart != today || acceptedMandate.AcceptedBy != mandatesPrincipalAgent ||
		acceptedMandate.Revision != 2 ||
		acceptedMandate.LicenceReference != mandatesPracticeNumber {
		t.Fatalf("accepted practitioner mandate = %+v", acceptedMandate)
	}

	read := journeyCall(t, a, "practitioner reads client VAT", http.MethodGet,
		mandatePath+"/tax-types/"+mandatesVAT, mandatesRepresentative, "")
	journeyStatus(t, "practitioner reads client VAT", read, http.StatusOK)
	var regs []mandatesRegistration
	journeyDecode(t, "practitioner reads client VAT", read, &regs)
	if len(regs) != 0 {
		t.Fatalf("client VAT before request = %+v, want none", regs)
	}
	if got := mandatesCount(t, a,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2
		 AND actor = $3 AND metadata->>'client' = $4 AND metadata->>'on_behalf_party' = $5
		 AND metadata->>'mandate' = $6`,
		mandate.Reference, mandatesReadProfile, mandatesPrincipalAgent,
		clientTaxpayer, client.Party, mandate.Reference); got != 1 {
		t.Fatalf("attributed practitioner read rows = %d, want 1", got)
	}
}

func TestJ43MandateSectionBrowserRun(t *testing.T) {
	t.Parallel()
	db := newTestDatabase(t, "j43browser")
	a := startApp(t, db.url)
	j := &mandatesJourney{app: a}
	now := a.clock.Now().UTC()
	j.today = now.Format(time.DateOnly)
	j.until = now.AddDate(0, 0, 30).Format(time.DateOnly)
	j.client = registerAndApproveTaxpayer(t, a, registrationSetup{
		Kind: "organisation", Applicant: mandatesClientToken,
	})
	j.representative = registerAndApproveTaxpayer(t, a, registrationSetup{
		Applicant: mandatesRepresentative, Profile: mandatesRepresentativeProfile(),
	})
	j.clientTaxpayer = mandatesTaxpayerByTIN(t, a, j.client.TIN)
	j.repTaxpayer = mandatesTaxpayerByTIN(t, a, j.representative.TIN)
	j.registerAgent(t)
	script := fmt.Sprintf(`
const url=%q, token=%q, tin=%q, agent=%q, from=%q, until=%q, repToken=%q, repTin=%q;
function check(ok, message) { if (!ok) throw new Error(message) }
const active = () => page.eval(() => document.activeElement.id)
await page.open(url)
await page.press("Tab")
check(await active()==="token", "token focus")
await page.type(token)
for (const id of ["referenceInput","resume","compare","kind","eid_assertion","create","manage"]) {
  await page.press("Tab")
  check(await active()===id, "tab order "+id)
}
await page.press("Enter")
await page.wait("#access:not([hidden])")
check(await active()==="tin", "tin focus")
check(await page.eval(()=>document.documentElement.scrollWidth<=innerWidth), "horizontal overflow in mandate section")
check(await page.eval(()=>[...document.querySelectorAll("#access input, #access select")]
  .every(el=>el.labels.length)), "unlabelled mandate control")
await page.type(tin)
await page.press("Enter")
await page.wait("#offer:not([hidden])")
check(await active()==="notice" && await page.eval(()=>document.getElementById("notice").textContent==="No mandates yet"), "empty mandates announcement")
await page.eval(()=>{
 const get=id=>document.getElementById(id)
 get("representative").value=%q
 get("valid_from").value=%q
 get("valid_until").value=%q
 for (const code of ["read_profile","request_tax_type","propose_profile_amendment"]) {
  document.querySelector('#offer input[name="actions"][value="'+code+'"]').click()
 }
 document.querySelector('#offer input[name="tax_types"][value="vat"]').click()
 get("grant").click()
})
await page.wait('[data-state="offered"]')
check(await page.eval(()=>document.getElementById("notice").textContent==="Offer sent. Waiting for representative acceptance."), "offered announcement")
const offeredCard = await page.eval(()=>{
 const card=document.querySelector('[data-state="offered"]')
 return {heading:card.querySelector("h3").textContent, details:card.querySelector("p").textContent}
})
check(offeredCard.heading==="Representative "+repTin+" · offered", "offered card heading "+offeredCard.heading)
check(offeredCard.details.includes(agent) && offeredCard.details.includes(from+" until "+until+" (exclusive)") &&
 offeredCard.details.includes("read profile") && offeredCard.details.includes("request tax type") &&
 offeredCard.details.includes("propose profile amendment") && offeredCard.details.includes("vat"),
 "offered card details "+offeredCard.details)
check(await page.eval(()=>document.getElementById("representative").value==="" &&
 !document.getElementById("representative").readOnly), "offer reset")
check(await page.eval(()=>document.documentElement.scrollWidth<=innerWidth), "horizontal overflow after offer")
const accepted = await page.eval(async ()=>{
 const card=document.querySelector('[data-state="offered"]')
 const response=await fetch("/api/v1/taxpayers/"+encodeURIComponent(%q)+"/mandates/"+
  encodeURIComponent(card.dataset.reference)+"/accept", {method:"POST",
  headers:{"X-Synthetic-Principal":%q,"Content-Type":"application/json"},body:"{}"})
 return response.status
})
check(accepted===200, "representative acceptance")
await page.eval(()=>document.getElementById("refresh").click())
await page.wait('[data-state="accepted"]')
check(await page.eval(()=>document.getElementById("mandates").innerText.includes("accepted")), "accepted card visible")
await page.click('[data-state="accepted"] button:first-of-type')
await page.wait("#endMandate:not([hidden])")
check(await active()==="reason", "revocation reason focus")
const revocationTitle = await page.eval(()=>document.getElementById("endTitle").textContent)
check(revocationTitle==="Revoke access for "+repTin, "revocation title "+revocationTitle)
await page.type("Client revoked term")
await page.press("Enter")
await page.wait('[data-state="revoked"]')
check(await page.eval(()=>document.getElementById("notice").textContent==="Access revoked."), "revoked announcement")
check(await page.eval(()=>document.querySelector('[data-state="revoked"] p').textContent.includes("Client revoked term")), "revocation reason shown")
check(await page.eval(()=>document.documentElement.scrollWidth<=innerWidth), "horizontal overflow after revocation")
const ended = await page.eval(async ()=>{
 const card=document.querySelector('[data-state="revoked"]')
 const response=await fetch("/api/v1/taxpayers/"+encodeURIComponent(%q)+"/mandates/"+
  encodeURIComponent(card.dataset.reference)+"/tax-types/vat", {method:"GET",
  headers:{"X-Synthetic-Principal":%q}})
 return response.status
})
check(ended===403, "delegated access ended")
console.log("journey passed")
`, a.baseURL+"/register", mandatesClientToken, j.client.TIN, j.agent.Reference,
		j.today, j.until, mandatesRepresentative, j.representative.TIN,
		j.agent.Reference, j.today, j.until,
		j.client.TIN, mandatesRepresentative, j.client.TIN, mandatesRepresentative)
	runBrowserJourney(t, db, script)
	if got := mandatesText(t, a,
		`SELECT state || ':' || revision::text || ':' || end_reason FROM representative_mandate WHERE client = $1`,
		j.clientTaxpayer); got != "revoked:3:Client revoked term" {
		t.Fatalf("browser mandate row = %q", got)
	}
}
