package e2e

import (
	"net/http"
	"strconv"
	"testing"
)

const (
	j40ReplacementsPath = "/document-replacements"
	j40EvidenceEvent    = "CITIZEN12345"
	j40EvidenceReview   = "SWAPREVIEW12345"
	j40SpouseProof      = "SPOUSEEVIDENCE1"
	j40NewDocument      = "000000001"
	j40SpouseDocument   = "000000009"
)

type j40DocumentKey struct {
	Kind           string `json:"kind"`
	Issuer         string `json:"issuer"`
	DocumentKind   string `json:"document_kind"`
	Number         string `json:"number"`
	DocumentExpiry string `json:"document_expiry"`
}

type j40StatutoryEvent struct {
	Reference          string   `json:"reference"`
	Party              string   `json:"party"`
	Type               string   `json:"type"`
	Reason             string   `json:"reason"`
	EventDate          string   `json:"event_date"`
	EvidenceReferences []string `json:"evidence_references"`
	AuthenticatedBy    string   `json:"authenticated_by"`
}

type j40Screening struct {
	Outcome    string `json:"outcome"`
	Candidates int    `json:"candidates"`
}

type j40IdentityCheck struct {
	Outcome        string `json:"outcome"`
	Reason         string `json:"reason"`
	BasisReference string `json:"basis_reference"`
}

type j40Replacement struct {
	Reference           string            `json:"reference"`
	Party               string            `json:"party"`
	Taxpayer            string            `json:"taxpayer"`
	TIN                 string            `json:"tin"`
	StatutoryEvent      j40StatutoryEvent `json:"statutory_event"`
	PreviousIdentity    string            `json:"previous_identity"`
	PreviousDocument    j40DocumentKey    `json:"previous_document"`
	CandidateDocument   j40DocumentKey    `json:"candidate_document"`
	Revision            int               `json:"revision"`
	TargetPartyRevision int               `json:"target_party_revision"`
	Reason              string            `json:"reason"`
	Requester           string            `json:"requester"`
	Office              string            `json:"office"`
	DecisionState       string            `json:"decision_state"`
	DecidedBy           string            `json:"decided_by"`
	DecisionReason      string            `json:"decision_reason"`
	Screening           j40Screening      `json:"screening"`
	IdentityCheck       j40IdentityCheck  `json:"identity_check"`
	SwappedIdentity     string            `json:"swapped_identity"`
	ArchivedIdentity    string            `json:"archived_identity"`
}

type j40TierRouting struct {
	Tier               int      `json:"tier"`
	DriverFields       []string `json:"driver_fields"`
	StepUpReference    string   `json:"step_up_reference"`
	EvidenceReferences []string `json:"evidence_references"`
}

type j40Application struct {
	Reference          string           `json:"reference"`
	State              string           `json:"state"`
	Revision           int              `json:"revision"`
	PriorPartyRevision int              `json:"prior_party_revision"`
	Party              string           `json:"party"`
	Taxpayer           *taxpayerSummary `json:"taxpayer"`
	TierRouting        *j40TierRouting  `json:"tier_routing"`
}

type j40Profile struct {
	Revision int `json:"revision"`
	Profile  struct {
		MaritalStatus string `json:"marital_status"`
		SpouseName    string `json:"spouse_name"`
		SpouseTIN     string `json:"spouse_tin"`
	} `json:"profile"`
	Taxpayer taxpayerSummary `json:"taxpayer"`
}

type j40State struct {
	Revision        int
	Identity        string
	Requests        string
	StatutoryEvents int64
	Marital         string
}

type j40Journey struct {
	t              *testing.T
	a              *app
	ada            approvedTaxpayer
	spouse         approvedTaxpayer
	adaRef         string
	replacementRef string
	amendmentRef   string
}

// TestJ40IdentityAndSpouseJourneyThroughProductionRoutes replaces a verified
// passport with a card through document replacement: a request without a
// statutory event changes nothing, screening is clear, self approval is refused
// and an independent checker swaps the active identity key. A change request then
// refuses a self-spouse link and a missing spouse name, and an independent
// approval applies the valid marital status and spouse link.
func TestJ40IdentityAndSpouseJourneyThroughProductionRoutes(t *testing.T) {
	t.Parallel()
	j := j40Start(t)
	base := j40State{
		Revision: 1, Identity: "active:AB123456",
		Requests: "0:", StatutoryEvents: 0, Marital: "::",
	}
	pending := base
	pending.Identity = "active:AB123456,pending:" + j40NewDocument
	pending.Requests = "1:pending"
	pending.StatutoryEvents = 1
	decided := pending
	decided.Revision = 2
	decided.Identity = "active:" + j40NewDocument + ",archived:AB123456"
	decided.Requests = "1:approved"
	married := decided
	married.Revision = 3
	married.Marital = "married:Grace Hopper:" + j.spouse.TIN

	steps := []struct {
		name string
		act  func()
		want j40State
	}{
		{"a replacement without a statutory event is refused naming the field", j.refusesEventlessProposal, base},
		{"a documented citizenship change is proposed with screening clear", j.proposesReplacement, pending},
		{"the proposing maker cannot approve the replacement", j.refusesSelfApproval, pending},
		{"an independent checker approves and swaps the identity key", j.approvesReplacement, decided},
		{"the owner and staff read the approved replacement request", j.readsDecision, decided},
		{"linking the taxpayer as their own spouse is refused naming spouse TIN", j.refusesSelfSpouse, decided},
		{"a married change without a spouse name is refused naming the field", j.refusesMissingSpouseName, decided},
		{"the owner submits the valid marital status and spouse link", j.submitsSpouseChange, decided},
		{"an independent checker approves the spouse link and profile shows it", j.approvesSpouseChange, married},
	}
	for _, step := range steps {
		t.Logf("%s", step.name)
		step.act()
		if got := j.snapshot(); got != step.want {
			t.Fatalf("%s state = %+v, want %+v", step.name, got, step.want)
		}
	}
}

func j40Start(t *testing.T) *j40Journey {
	t.Helper()
	dir := t.TempDir()
	claims := eidClaims(j40SpouseDocument, "Grace", "Hopper", "1985-05-05", "female")
	writeEIDAssertion(t, dir, "spouse", claims)
	a := startAppWithEnvironment(t, newTestDatabase(t, "j40identity").url, nil, false,
		map[string]string{"CIVICLEVY_EID_DIR": dir})
	passport := validIndividualProfile()
	passport["identity"] = map[string]any{
		"document_kind": "passport", "issuing_country": "AWAY",
		"document_number": "AB123456", "document_expiry": "2028-01-01",
	}
	ada := registerAndApproveTaxpayer(t, a, registrationSetup{Profile: passport})
	adaRef := readJSONString(t, a.store, `SELECT reference FROM taxpayer WHERE tin = $1`, ada.TIN)
	spouseProfile := eidIndividualProfile(claims, map[string]any{
		"contact":        map[string]any{"email": "grace@example.test", "phone": "+19876543"},
		"bank_reference": "BANKU1234567",
	})
	spouse := registerApprovedEIDIndividual(t, a, testTokenApplicant2, "spouse", spouseProfile)
	return &j40Journey{t: t, a: a, ada: ada, spouse: spouse, adaRef: adaRef}
}

func (j *j40Journey) replacementsPath() string {
	return "/api/v1/taxpayers/" + j.ada.TIN + j40ReplacementsPath
}

func (j *j40Journey) proposalBody(t *testing.T, candidate string, event bool) string {
	t.Helper()
	body := map[string]any{
		"revision":  1,
		"candidate": map[string]any{"document_kind": "card", "issuing_country": "HOME", "document_number": candidate},
		"reason":    "documented change",
	}
	if event {
		body["statutory_event"] = map[string]any{
			"type": "citizenship_change", "evidence_references": []string{j40EvidenceEvent},
			"event_date": "2026-12-15", "reason": "documented statutory event",
		}
	}
	return journeyBody(t, "propose document replacement", body)
}

func (j *j40Journey) refusesEventlessProposal() {
	j.t.Helper()
	resp := journeyCall(j.t, j.a, "eventless replacement", http.MethodPost,
		j.replacementsPath(), testTokenMakerA, j.proposalBody(j.t, j40NewDocument, false))
	problem := journeyProblemBody(j.t, "eventless replacement", resp, http.StatusUnprocessableEntity)
	issue := requireJourneyIssue(j.t, "eventless replacement", problem, "/statutory_event", "missing")
	requireJourneyTrue(j.t, "eventless replacement has detail", issue.Detail != "")
}

func (j *j40Journey) proposesReplacement() {
	j.t.Helper()
	resp := journeyCall(j.t, j.a, "propose replacement", http.MethodPost,
		j.replacementsPath(), testTokenMakerA, j.proposalBody(j.t, j40NewDocument, true))
	journeyStatus(j.t, "propose replacement", resp, http.StatusOK)
	var request j40Replacement
	journeyDecode(j.t, "propose replacement", resp, &request)
	j.replacementRef = request.Reference
	j40AssertPending(j.t, j, request)
}

func j40AssertPending(t *testing.T, j *j40Journey, request j40Replacement) {
	t.Helper()
	requireJourneyEqual(t, "replacement reference", request.Reference != "", true)
	requireJourneyEqual(t, "replacement party", request.Party, j.ada.Party)
	requireJourneyEqual(t, "replacement taxpayer", request.Taxpayer+":"+request.TIN, j.adaRef+":"+j.ada.TIN)
	requireJourneyEqual(t, "replacement previous document", request.PreviousDocument.DocumentKind+":"+request.PreviousDocument.Issuer+":"+request.PreviousDocument.Number,
		"passport:AWAY:AB123456")
	requireJourneyEqual(t, "replacement candidate document", request.CandidateDocument.DocumentKind+":"+request.CandidateDocument.Issuer+":"+request.CandidateDocument.Number,
		"card:HOME:"+j40NewDocument)
	requireJourneyEqual(t, "replacement event", request.StatutoryEvent.Type+":"+request.StatutoryEvent.EventDate+":"+request.StatutoryEvent.AuthenticatedBy,
		"citizenship_change:2026-12-15:principal-maker-a")
	requireJourneyEqual(t, "replacement event evidence", len(request.StatutoryEvent.EvidenceReferences), 1)
	requireJourneyEqual(t, "replacement evidence value", request.StatutoryEvent.EvidenceReferences[0], j40EvidenceEvent)
	requireJourneyEqual(t, "replacement screening", request.Screening.Outcome+":"+strconv.Itoa(request.Screening.Candidates), "clear:0")
	requireJourneyEqual(t, "replacement identity check", request.IdentityCheck.Outcome, "passed")
	requireJourneyEqual(t, "replacement state", request.DecisionState, "pending")
	requireJourneyEqual(t, "replacement requester", request.Requester+":"+request.Office, "principal-maker-a:A")
	requireJourneyEqual(t, "replacement revision", request.Revision, 1)
	requireJourneyEqual(t, "replacement target revision", request.TargetPartyRevision, 1)
	requireJourneyEqual(t, "replacement swap is pending", request.SwappedIdentity+":"+request.ArchivedIdentity, ":")
}

func (j *j40Journey) decisionPath(action string) string {
	return j.replacementsPath() + "/" + j.replacementRef + "/" + action
}

func (j *j40Journey) refusesSelfApproval() {
	j.t.Helper()
	body := journeyBody(j.t, "self approve replacement", map[string]any{"revision": 1, "reason": "self approval"})
	resp := journeyCall(j.t, j.a, "self approve replacement", http.MethodPost,
		j.decisionPath("approve"), testTokenMakerA, body)
	journeyProblem(j.t, "self approve replacement", resp, http.StatusForbidden)
}

func (j *j40Journey) approvesReplacement() {
	j.t.Helper()
	body := journeyBody(j.t, "approve replacement", map[string]any{"revision": 1, "reason": "screening clear and citizenship evidence reviewed"})
	resp := journeyCall(j.t, j.a, "approve replacement", http.MethodPost,
		j.decisionPath("approve"), testTokenCheckerA, body)
	journeyStatus(j.t, "approve replacement", resp, http.StatusOK)
	var request j40Replacement
	journeyDecode(j.t, "approve replacement", resp, &request)
	requireJourneyEqual(j.t, "approved replacement state", request.DecisionState, "approved")
	requireJourneyEqual(j.t, "approved replacement decider", request.DecidedBy+":"+request.DecisionReason,
		"principal-checker-a:screening clear and citizenship evidence reviewed")
	requireJourneyEqual(j.t, "approved replacement screening", request.Screening.Outcome, "clear")
	requireJourneyEqual(j.t, "approved replacement identity check", request.IdentityCheck.Outcome, "passed")
	requireJourneyEqual(j.t, "approved replacement swapped", request.SwappedIdentity != "", true)
	requireJourneyEqual(j.t, "approved replacement archived", request.ArchivedIdentity != "", true)
	requireJourneyEqual(j.t, "swapped identity number", readJSONString(j.t, j.a.store,
		`SELECT number FROM identity_record WHERE reference = $1 AND state = 'active'`, request.SwappedIdentity), j40NewDocument)
}

func (j *j40Journey) readsDecision() {
	j.t.Helper()
	for _, reader := range []struct{ name, token string }{
		{"owner", testTokenApplicant1}, {"maker", testTokenMakerA},
	} {
		resp := journeyCall(j.t, j.a, "list replacements "+reader.name, http.MethodGet,
			j.replacementsPath(), reader.token, "")
		journeyStatus(j.t, "list replacements "+reader.name, resp, http.StatusOK)
		var list []j40Replacement
		journeyDecode(j.t, "list replacements "+reader.name, resp, &list)
		requireJourneyEqual(j.t, "listed replacement count "+reader.name, len(list), 1)
		requireJourneyEqual(j.t, "listed replacement "+reader.name,
			list[0].Reference+":"+list[0].DecisionState, j.replacementRef+":approved")
	}
}

func (j *j40Journey) amendmentBody(t *testing.T, profile map[string]any) string {
	t.Helper()
	body, err := draftBody("individual", "profile_amendment", profile)
	if err != nil {
		t.Fatalf("encode spouse amendment: %v", err)
	}
	return body
}

func (j *j40Journey) refusesSelfSpouse() {
	j.t.Helper()
	profile := validIndividualProfile()
	profile["marital_status"] = "married"
	profile["spouse_name"] = "Grace Hopper"
	profile["spouse_tin"] = j.ada.TIN
	resp := journeyCall(j.t, j.a, "self spouse link", http.MethodPost,
		"/api/v1/parties/drafts", testTokenApplicant1, j.amendmentBody(j.t, profile))
	problem := journeyProblemBody(j.t, "self spouse link", resp, http.StatusUnprocessableEntity)
	issue := requireJourneyIssue(j.t, "self spouse link", problem, "/profile/spouse_tin", "invalid_tin")
	requireJourneyEqual(j.t, "self spouse link detail", issue.Detail, "provide a valid individual TIN")
}

func (j *j40Journey) createsSpouseDraft(profile map[string]any, step string) draftResponse {
	j.t.Helper()
	resp := journeyCall(j.t, j.a, step, http.MethodPost,
		"/api/v1/parties/drafts", testTokenApplicant1, j.amendmentBody(j.t, profile))
	journeyStatus(j.t, step, resp, http.StatusCreated)
	var draft draftResponse
	journeyDecode(j.t, step, resp, &draft)
	requireJourneyEqual(j.t, step+" purpose", draft.Purpose+":"+draft.SubjectParty, "profile_amendment:"+j.ada.Party)
	requireJourneyEqual(j.t, step+" prior revision", draft.PriorPartyRevision, 2)
	return draft
}

func (j *j40Journey) refusesMissingSpouseName() {
	j.t.Helper()
	profile := validIndividualProfile()
	profile["marital_status"] = "married"
	draft := j.createsSpouseDraft(profile, "married missing spouse name")
	resp := journeyCall(j.t, j.a, "submit missing spouse name", http.MethodPost,
		"/api/v1/registrations/"+draft.Reference+"/submit", testTokenApplicant1,
		journeyBody(j.t, "submit missing spouse name", map[string]any{"revision": draft.Revision}))
	problem := journeyProblemBody(j.t, "submit missing spouse name", resp, http.StatusUnprocessableEntity)
	issue := requireJourneyIssue(j.t, "submit missing spouse name", problem, "/profile/spouse_name", "missing")
	requireJourneyTrue(j.t, "missing spouse name has detail", issue.Detail != "")
	requireJourneyEqual(j.t, "refused amendment stays draft", readJSONString(j.t, j.a.store,
		`SELECT state FROM party_application WHERE reference = $1`, draft.Reference), "draft")
}

func (j *j40Journey) submitsSpouseChange() {
	j.t.Helper()
	profile := validIndividualProfile()
	profile["marital_status"] = "married"
	profile["spouse_name"] = "Grace Hopper"
	profile["spouse_tin"] = j.spouse.TIN
	draft := j.createsSpouseDraft(profile, "open spouse amendment")
	body := journeyBody(j.t, "submit spouse amendment", map[string]any{
		"revision": draft.Revision, "step_up_proof": "step-up-proof-123",
		"evidence_references": []string{j40SpouseProof},
	})
	resp := journeyCall(j.t, j.a, "submit spouse amendment", http.MethodPost,
		"/api/v1/registrations/"+draft.Reference+"/submit", testTokenApplicant1, body)
	journeyStatus(j.t, "submit spouse amendment", resp, http.StatusOK)
	var app j40Application
	journeyDecode(j.t, "submit spouse amendment", resp, &app)
	j.amendmentRef = draft.Reference
	requireJourneyEqual(j.t, "spouse amendment state", app.State, "submitted")
	requireJourneyEqual(j.t, "spouse amendment party", app.Party, j.ada.Party)
	requireJourneyEqual(j.t, "spouse amendment prior", app.PriorPartyRevision, 2)
	requireJourneyEqual(j.t, "spouse amendment tier", app.TierRouting.Tier, 3)
	requireJourneyEqual(j.t, "spouse amendment step up", app.TierRouting.StepUpReference != "", true)
	requireJourneyEqual(j.t, "spouse amendment evidence", len(app.TierRouting.EvidenceReferences), 1)
	requireJourneyEqual(j.t, "spouse amendment evidence value", app.TierRouting.EvidenceReferences[0], j40SpouseProof)
	requireJourneyEqual(j.t, "spouse amendment drivers", len(app.TierRouting.DriverFields), 3)
}

func (j *j40Journey) approvesSpouseChange() {
	j.t.Helper()
	resp := journeyCall(j.t, j.a, "approve spouse amendment", http.MethodPost,
		"/api/v1/registrations/"+j.amendmentRef+"/approve", testTokenCheckerA, mustApprove(1))
	journeyStatus(j.t, "approve spouse amendment", resp, http.StatusOK)
	var app j40Application
	journeyDecode(j.t, "approve spouse amendment", resp, &app)
	requireJourneyEqual(j.t, "approved spouse state", app.State+":"+app.Party, "completed:"+j.ada.Party)
	requireJourneyTrue(j.t, "approved spouse taxpayer", app.Taxpayer != nil && app.Taxpayer.TIN == j.ada.TIN)
	view := j40ReadProfile(j.t, j.a)
	requireJourneyEqual(j.t, "own profile revision", view.Revision, 3)
	requireJourneyEqual(j.t, "own profile marital", view.Profile.MaritalStatus+":"+view.Profile.SpouseName+":"+view.Profile.SpouseTIN,
		"married:Grace Hopper:"+j.spouse.TIN)
	requireJourneyEqual(j.t, "own profile TIN", view.Taxpayer.TIN, j.ada.TIN)
}

func j40ReadProfile(t *testing.T, a *app) j40Profile {
	t.Helper()
	resp := journeyCall(t, a, "own profile", http.MethodGet, "/api/v1/profile", testTokenApplicant1, "")
	journeyStatus(t, "own profile", resp, http.StatusOK)
	var view j40Profile
	journeyDecode(t, "own profile", resp, &view)
	return view
}

func (j *j40Journey) snapshot() j40State {
	j.t.Helper()
	return j40State{
		Revision: maintenanceInt(j.t, j.a,
			`SELECT revision FROM party WHERE reference = $1`, j.ada.Party),
		Identity: readJSONString(j.t, j.a.store,
			`SELECT COALESCE(string_agg(state || ':' || number, ',' ORDER BY state, number), '')
			 FROM identity_record WHERE party = $1`, j.ada.Party),
		Requests: readJSONString(j.t, j.a.store,
			`SELECT (SELECT count(*) FROM document_replacement_request WHERE party = $1)::text || ':' ||
			 COALESCE((SELECT decision_state FROM document_replacement_request
			   WHERE party = $1 ORDER BY created_at DESC, reference DESC LIMIT 1), '')`, j.ada.Party),
		StatutoryEvents: readJSONCount(j.t, j.a.store,
			`SELECT count(*) FROM statutory_event WHERE party = $1`, j.ada.Party),
		Marital: readJSONString(j.t, j.a.store,
			`SELECT COALESCE(profile->>'marital_status', '') || ':' || COALESCE(profile->>'spouse_name', '') || ':' ||
			        COALESCE(profile->>'spouse_tin', '')
			 FROM party_profile_version WHERE party = $1 ORDER BY revision DESC LIMIT 1`, j.ada.Party),
	}
}
