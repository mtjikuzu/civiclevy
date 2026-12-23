package e2e

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

const (
	maintenanceDraftsPath        = "/api/v1/parties/drafts"
	maintenanceRegistrationsPath = "/api/v1/registrations/"
	maintenanceProfilePath       = "/api/v1/profile"
	maintenanceReviewQueuePath   = "/api/v1/registrations/review-queue"
	maintenancePhonePath         = "/profile/contact/phone"
	maintenanceAddressPath       = "/profile/addresses/0/first_line"
	maintenanceBankPath          = "/profile/bank_reference"

	maintenanceInitialPhone   = "+12345678"
	maintenanceNewPhone       = "+19876543"
	maintenanceInitialEmail   = "ada@example.test"
	maintenanceInitialAddress = "1 Main St"
	maintenanceNewAddress     = "2 Held Road"
	maintenanceInitialBank    = "BANKREF12345"
	maintenanceNewBank        = "BANKU1234567"
	maintenanceBadBank        = "BANKNOPE0009"
	maintenanceTurnoverProof  = "TURNOVERPROOF"
	maintenanceSamplePDF      = "%PDF-1.7\nscan\n%%EOF"
)

type maintenanceRouting struct {
	Tier                 int            `json:"tier"`
	Rule                 string         `json:"rule"`
	DriverFields         []string       `json:"driver_fields"`
	FieldTiers           map[string]int `json:"field_tiers"`
	OneTimeVerified      bool           `json:"one_time_verified"`
	RegistryCheckOutcome string         `json:"registry_check_outcome"`
	StepUpReference      string         `json:"step_up_reference"`
	EvidenceReferences   []string       `json:"evidence_references"`
	BankDetailsChanged   bool           `json:"bank_details_changed"`
	RefundsHeld          int            `json:"refunds_held"`
	ClearanceSource      string         `json:"clearance_source"`
	ClearedBy            string         `json:"cleared_by"`
	Reviewer             string         `json:"reviewer"`
	ReviewEvidence       []string       `json:"review_evidence_references"`
}

type maintenanceApplication struct {
	Reference          string              `json:"reference"`
	State              string              `json:"state"`
	Revision           int                 `json:"revision"`
	PriorPartyRevision int                 `json:"prior_party_revision"`
	Party              string              `json:"party"`
	Holds              []string            `json:"holds"`
	TierRouting        *maintenanceRouting `json:"tier_routing"`
	Taxpayer           *taxpayerSummary    `json:"taxpayer"`
}

type maintenanceProfileView struct {
	Revision int `json:"revision"`
	Profile  struct {
		Contact struct {
			Email *string `json:"email"`
			Phone *string `json:"phone"`
		} `json:"contact"`
		Addresses []struct {
			FirstLine *string `json:"first_line"`
		} `json:"addresses"`
		BankReference *string `json:"bank_reference"`
	} `json:"profile"`
	Taxpayer taxpayerSummary `json:"taxpayer"`
}

func maintenanceValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func maintenanceProfile() map[string]any {
	profile := validIndividualProfile()
	profile["annual_turnover"] = "500000.00"
	return profile
}

func maintenanceText(t *testing.T, a *app, query string, args ...any) string {
	t.Helper()
	var value string
	if err := a.store.QueryRow(t.Context(), query, args...).Scan(&value); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return value
}

func maintenanceInt(t *testing.T, a *app, query string, args ...any) int {
	t.Helper()
	var value int
	if err := a.store.QueryRow(t.Context(), query, args...).Scan(&value); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return value
}

func maintenanceBool(t *testing.T, a *app, query string, args ...any) bool {
	t.Helper()
	var value bool
	if err := a.store.QueryRow(t.Context(), query, args...).Scan(&value); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return value
}

func maintenanceRequest(t *testing.T, a *app, method, path, token string, data any, want int) httpResult {
	t.Helper()
	body := ""
	if data != nil {
		encoded, err := encodeBody(data)
		if err != nil {
			t.Fatalf("encode %s %s: %v", method, path, err)
		}
		body = encoded
	}
	resp, err := a.do(t.Context(), method, path, token, body, "")
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	if err := expectStatus(method+" "+path, resp, want); err != nil {
		t.Fatal(err)
	}
	return resp
}

func maintenanceDecodeApplication(t *testing.T, resp httpResult) maintenanceApplication {
	t.Helper()
	var app maintenanceApplication
	if err := decodeBody("application", resp, &app); err != nil {
		t.Fatal(err)
	}
	return app
}

func maintenanceDecodeProblem(t *testing.T, resp httpResult, wantStatus int) api.Problem {
	t.Helper()
	if err := checkProblem("problem response", resp, wantStatus); err != nil {
		t.Fatal(err)
	}
	var problem api.Problem
	if err := json.Unmarshal(resp.Body, &problem); err != nil {
		t.Fatalf("decode problem body %q: %v", string(resp.Body), err)
	}
	return problem
}

func maintenanceRequireFieldProblem(t *testing.T, resp httpResult, status int, want api.FieldError) {
	t.Helper()
	problem := maintenanceDecodeProblem(t, resp, status)
	if len(problem.Errors) != 1 || problem.Errors[0] != want {
		t.Fatalf("problem errors = %+v, want one error %+v", problem.Errors, want)
	}
}

func maintenanceOwnProfile(t *testing.T, a *app) maintenanceProfileView {
	t.Helper()
	resp := maintenanceRequest(t, a, http.MethodGet, maintenanceProfilePath, testTokenApplicant1, nil, http.StatusOK)
	var view maintenanceProfileView
	if err := decodeBody("own profile", resp, &view); err != nil {
		t.Fatal(err)
	}
	return view
}

func maintenanceCreateAmendment(t *testing.T, a *app, profile map[string]any) draftResponse {
	t.Helper()
	body, err := draftBody("individual", "profile_amendment", profile)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := a.do(t.Context(), http.MethodPost, maintenanceDraftsPath, testTokenApplicant1, body, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := expectStatus("create profile amendment", resp, http.StatusCreated); err != nil {
		t.Fatal(err)
	}
	var draft draftResponse
	if err := decodeBody("profile amendment draft", resp, &draft); err != nil {
		t.Fatal(err)
	}
	if draft.Purpose != "profile_amendment" || draft.Owner != "principal-applicant-1" ||
		draft.SubjectParty == "" || draft.PriorPartyRevision < 1 || draft.State != "draft" || draft.Revision != 1 {
		t.Fatalf("profile amendment draft = %+v", draft)
	}
	return draft
}

type maintenanceTaxpayer struct {
	party        string
	tin          string
	registration string
	taxpayer     string
}

func maintenanceRegisterApprovedIndividual(t *testing.T, a *app) maintenanceTaxpayer {
	t.Helper()
	body, err := draftBody("individual", "full", maintenanceProfile())
	if err != nil {
		t.Fatal(err)
	}
	created, err := a.do(t.Context(), http.MethodPost, maintenanceDraftsPath, testTokenApplicant1, body, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := expectStatus("create registration draft", created, http.StatusCreated); err != nil {
		t.Fatal(err)
	}
	var draft draftResponse
	if err := decodeBody("registration draft", created, &draft); err != nil {
		t.Fatal(err)
	}
	submitted := maintenanceRequest(t, a, http.MethodPost,
		maintenanceRegistrationsPath+draft.Reference+"/submit", testTokenApplicant1, map[string]any{"revision": 1}, http.StatusOK)
	if app := maintenanceDecodeApplication(t, submitted); app.State != "submitted" {
		t.Fatalf("registration state = %q, want submitted", app.State)
	}
	approved := maintenanceRequest(t, a, http.MethodPost,
		maintenanceRegistrationsPath+draft.Reference+"/approve", testTokenCheckerA, map[string]any{"revision": 1}, http.StatusOK)
	app := maintenanceDecodeApplication(t, approved)
	if app.State != "completed" || app.Party == "" || app.Taxpayer == nil || app.Taxpayer.TIN == "" || app.Taxpayer.Reference == "" {
		t.Fatalf("approved registration = %+v", app)
	}
	return maintenanceTaxpayer{party: app.Party, tin: app.Taxpayer.TIN, registration: draft.Reference, taxpayer: app.Taxpayer.Reference}
}

func maintenanceActivateVAT(t *testing.T, a *app, tp maintenanceTaxpayer) {
	t.Helper()
	evidencePath := maintenanceDraftsPath + "/" + tp.registration + "/evidence"
	maintenanceRequest(t, a, http.MethodPost, evidencePath, testTokenApplicant1, map[string]any{
		"revision": 1, "reference": maintenanceTurnoverProof,
		"media_type": "application/pdf", "content": []byte(maintenanceSamplePDF),
	}, http.StatusCreated)
	maintenanceRequest(t, a, http.MethodPost, evidencePath+"/"+maintenanceTurnoverProof, testTokenCheckerA,
		map[string]any{"revision": 1, "version": 1, "action": "verify"}, http.StatusOK)
	requested := maintenanceRequest(t, a, http.MethodPost, "/api/v1/taxpayers/"+tp.tin+"/tax-types",
		testTokenApplicant1, map[string]any{"selections": []any{
			map[string]any{"type": "vat", "requested_start": testInstant.Format(time.DateOnly)},
		}}, http.StatusOK)
	var batch typeRegistrationBatch
	if err := decodeBody("VAT request", requested, &batch); err != nil {
		t.Fatal(err)
	}
	if len(batch.Registrations) != 1 || batch.Registrations[0].Type != "vat" {
		t.Fatalf("VAT request batch = %+v", batch)
	}
	approved := maintenanceRequest(t, a, http.MethodPost,
		"/api/v1/taxpayers/"+tp.tin+"/tax-types/"+batch.Registrations[0].Reference+"/approve",
		testTokenCheckerA, map[string]any{"revision": 1}, http.StatusOK)
	var active typeRegistration
	if err := decodeBody("VAT approval", approved, &active); err != nil {
		t.Fatal(err)
	}
	if active.Type != "vat" || active.State != "active" {
		t.Fatalf("VAT approval = %+v, want active", active)
	}
}

type maintenanceStep[S comparable] struct {
	name string
	act  func(*testing.T)
	want S
}

func maintenanceRunSteps[S comparable](t *testing.T, snapshot func(*testing.T) S, steps []maintenanceStep[S]) {
	t.Helper()
	for _, step := range steps {
		t.Logf("%s", step.name)
		step.act(t)
		if got := snapshot(t); got != step.want {
			t.Fatalf("%s: state = %+v, want %+v", step.name, got, step.want)
		}
	}
}

type phoneJourneyState struct {
	revision      int
	phone         string
	email         string
	versions      int
	appState      string
	tier          int
	oneTime       bool
	drivers       string
	alerts        int
	submittedRows int
}

type phoneJourney struct {
	app        *app
	tp         maintenanceTaxpayer
	currentApp string
}

func (j *phoneJourney) snapshot(t *testing.T) phoneJourneyState {
	t.Helper()
	view := maintenanceOwnProfile(t, j.app)
	return phoneJourneyState{
		revision: maintenanceInt(t, j.app, `SELECT revision FROM party WHERE reference = $1`, j.tp.party),
		phone:    maintenanceValue(view.Profile.Contact.Phone),
		email:    maintenanceValue(view.Profile.Contact.Email),
		versions: maintenanceInt(t, j.app, `SELECT count(*) FROM party_profile_version WHERE party = $1`, j.tp.party),
		appState: maintenanceText(t, j.app, `SELECT state FROM party_application WHERE reference = $1`, j.currentApp),
		tier: maintenanceInt(t, j.app,
			`SELECT COALESCE((SELECT tier FROM amendment_tier_route WHERE application = $1), 0)`, j.currentApp),
		oneTime: maintenanceBool(t, j.app,
			`SELECT COALESCE((SELECT one_time_verified FROM amendment_tier_route WHERE application = $1), false)`, j.currentApp),
		drivers: maintenanceText(t, j.app,
			`SELECT COALESCE((SELECT array_to_string(driver_fields, ',') FROM amendment_tier_route
			 WHERE application = $1), '')`, j.currentApp),
		alerts: maintenanceInt(t, j.app,
			`SELECT count(*) FROM contact_alert WHERE application = $1 AND state = 'dispatched'`, j.currentApp),
		submittedRows: maintenanceInt(t, j.app,
			`SELECT count(*) FROM party_application WHERE reference = $1 AND state IN ('submitted', 'held')`, j.currentApp),
	}
}

func (j *phoneJourney) open(t *testing.T) {
	t.Helper()
	profile := maintenanceProfile()
	profile["contact"] = map[string]any{"email": maintenanceInitialEmail, "phone": maintenanceNewPhone}
	draft := maintenanceCreateAmendment(t, j.app, profile)
	j.currentApp = draft.Reference
	if draft.PriorPartyRevision != 1 {
		t.Fatalf("prior party revision = %d, want 1", draft.PriorPartyRevision)
	}
}

func (j *phoneJourney) submitMissingCode(t *testing.T) {
	t.Helper()
	resp := maintenanceRequest(t, j.app, http.MethodPost,
		maintenanceRegistrationsPath+j.currentApp+"/submit", testTokenApplicant1,
		map[string]any{"revision": 1}, http.StatusUnprocessableEntity)
	maintenanceRequireFieldProblem(t, resp, http.StatusUnprocessableEntity, api.FieldError{
		Pointer: "/one_time_code", Reason: "missing", Detail: "one-time code is required",
	})
}

func (j *phoneJourney) submitWrongCode(t *testing.T) {
	t.Helper()
	resp := maintenanceRequest(t, j.app, http.MethodPost,
		maintenanceRegistrationsPath+j.currentApp+"/submit", testTokenApplicant1,
		map[string]any{"revision": 1, "one_time_code": "000000"}, http.StatusUnprocessableEntity)
	maintenanceRequireFieldProblem(t, resp, http.StatusUnprocessableEntity, api.FieldError{
		Pointer: "/one_time_code", Reason: "invalid", Detail: "one-time code verification failed",
	})
}

func (j *phoneJourney) assertTierOneCompleted(t *testing.T, app maintenanceApplication) {
	t.Helper()
	if app.State != "completed" || len(app.Holds) != 0 {
		t.Fatalf("completed phone change = %+v", app)
	}
	route := app.TierRouting
	if route == nil || route.Tier != 1 || !route.OneTimeVerified ||
		len(route.DriverFields) != 1 || route.DriverFields[0] != maintenancePhonePath ||
		route.FieldTiers[maintenancePhonePath] != 1 || route.RegistryCheckOutcome != "" {
		t.Fatalf("tier 1 route = %+v", route)
	}
}

func (j *phoneJourney) assertNoReview(t *testing.T) {
	t.Helper()
	queueResp := maintenanceRequest(t, j.app, http.MethodGet, maintenanceReviewQueuePath, testTokenCheckerA, nil, http.StatusOK)
	var queue []maintenanceApplication
	if err := decodeBody("review queue", queueResp, &queue); err != nil {
		t.Fatal(err)
	}
	for _, queued := range queue {
		if queued.Reference == j.currentApp {
			t.Fatalf("tier 1 phone change appeared in review queue: %+v", queued)
		}
	}
}

func (j *phoneJourney) assertAlerts(t *testing.T) {
	t.Helper()
	for _, alert := range []struct{ side, recipient string }{
		{"old", maintenanceInitialPhone},
		{"new", maintenanceNewPhone},
	} {
		count := maintenanceInt(t, j.app,
			`SELECT count(*) FROM contact_alert
			 WHERE application = $1 AND field_path = $2 AND channel = 'phone'
			   AND side = $3 AND recipient = $4 AND state = 'dispatched'`,
			j.currentApp, maintenancePhonePath, alert.side, alert.recipient)
		if count != 1 {
			t.Fatalf("%s phone alert to %q = %d, want 1", alert.side, alert.recipient, count)
		}
	}
}

func (j *phoneJourney) submitCorrectCode(t *testing.T) {
	t.Helper()
	resp := maintenanceRequest(t, j.app, http.MethodPost,
		maintenanceRegistrationsPath+j.currentApp+"/submit", testTokenApplicant1,
		map[string]any{"revision": 1, "one_time_code": "123456"}, http.StatusOK)
	j.assertTierOneCompleted(t, maintenanceDecodeApplication(t, resp))
	view := maintenanceOwnProfile(t, j.app)
	if view.Revision != 2 || maintenanceValue(view.Profile.Contact.Phone) != maintenanceNewPhone {
		t.Fatalf("own profile after phone change = %+v", view)
	}
	j.assertNoReview(t)
	j.assertAlerts(t)
}

// TestJ33ContactChangeJourneyThroughHTTP changes a taxpayer's phone over real
// HTTP on the production wiring. Missing and wrong one-time codes are refused
// with a problem naming the field and change nothing. The correct code applies
// the change at once, sends both alerts and never enters human review.
func TestJ33ContactChangeJourneyThroughHTTP(t *testing.T) {
	t.Parallel()
	j := &phoneJourney{app: startApp(t, newTestDatabase(t, "maint-phone").url)}
	j.tp = maintenanceRegisterApprovedIndividual(t, j.app)
	unchanged := phoneJourneyState{
		revision: 1, phone: maintenanceInitialPhone, email: maintenanceInitialEmail,
		versions: 1, appState: "draft", tier: 0, oneTime: false, drivers: "", alerts: 0, submittedRows: 0,
	}
	steps := []maintenanceStep[phoneJourneyState]{
		{name: "the taxpayer opens a phone change request", act: j.open, want: unchanged},
		{name: "a missing one-time code is refused without changing the phone", act: j.submitMissingCode, want: unchanged},
		{name: "a wrong one-time code is refused without changing the phone", act: j.submitWrongCode, want: unchanged},
		{
			name: "the correct one-time code applies the phone with both alerts and no review",
			act:  j.submitCorrectCode,
			want: phoneJourneyState{
				revision: 2, phone: maintenanceNewPhone, email: maintenanceInitialEmail,
				versions: 2, appState: "completed", tier: 1, oneTime: true, drivers: maintenancePhonePath,
				alerts: 2, submittedRows: 0,
			},
		},
	}
	maintenanceRunSteps(t, j.snapshot, steps)
}

type addressJourneyState struct {
	revision       int
	address        string
	versions       int
	appState       string
	holds          string
	tier           int
	outcome        string
	clearance      string
	clearedBy      string
	reviewer       string
	reviewEvidence string
}

type addressJourney struct {
	app        *app
	tp         maintenanceTaxpayer
	currentApp string
}

func (j *addressJourney) snapshot(t *testing.T) addressJourneyState {
	t.Helper()
	return addressJourneyState{
		revision: maintenanceInt(t, j.app, `SELECT revision FROM party WHERE reference = $1`, j.tp.party),
		address: maintenanceText(t, j.app,
			`SELECT COALESCE(profile->'addresses'->0->>'first_line', '') FROM party_profile_version
			 WHERE party = $1 ORDER BY revision DESC LIMIT 1`, j.tp.party),
		versions: maintenanceInt(t, j.app, `SELECT count(*) FROM party_profile_version WHERE party = $1`, j.tp.party),
		appState: maintenanceText(t, j.app, `SELECT state FROM party_application WHERE reference = $1`, j.currentApp),
		holds: maintenanceText(t, j.app,
			`SELECT array_to_string(holds, ',') FROM party_application WHERE reference = $1`, j.currentApp),
		tier: maintenanceInt(t, j.app,
			`SELECT COALESCE((SELECT tier FROM amendment_tier_route WHERE application = $1), 0)`, j.currentApp),
		outcome: maintenanceText(t, j.app,
			`SELECT COALESCE((SELECT registry_check_outcome FROM amendment_tier_route
			 WHERE application = $1), '')`, j.currentApp),
		clearance: maintenanceText(t, j.app,
			`SELECT COALESCE((SELECT clearance_source FROM amendment_tier_route
			 WHERE application = $1), '')`, j.currentApp),
		clearedBy: maintenanceText(t, j.app,
			`SELECT COALESCE((SELECT cleared_by FROM amendment_tier_route
			 WHERE application = $1), '')`, j.currentApp),
		reviewer: maintenanceText(t, j.app,
			`SELECT COALESCE((SELECT reviewer FROM amendment_tier_route
			 WHERE application = $1), '')`, j.currentApp),
		reviewEvidence: maintenanceText(t, j.app,
			`SELECT COALESCE((SELECT array_to_string(review_evidence_references, ',')
			 FROM amendment_tier_route WHERE application = $1), '')`, j.currentApp),
	}
}

func (j *addressJourney) open(t *testing.T) {
	t.Helper()
	profile := maintenanceProfile()
	profile["addresses"] = []any{map[string]any{
		"use": "physical", "first_line": maintenanceNewAddress, "locality": "Town",
		"region": "NORTH", "postal_code": "12345", "country": "HOME",
	}}
	draft := maintenanceCreateAmendment(t, j.app, profile)
	j.currentApp = draft.Reference
}

func (j *addressJourney) assertTierTwoRoute(t *testing.T, route *maintenanceRouting) {
	t.Helper()
	if route == nil || route.Tier != 2 || route.RegistryCheckOutcome != "blocked" ||
		len(route.DriverFields) != 1 || route.DriverFields[0] != maintenanceAddressPath ||
		route.BankDetailsChanged || route.RefundsHeld != 0 {
		t.Fatalf("tier 2 route = %+v", route)
	}
}

func (j *addressJourney) submitHeld(t *testing.T) {
	t.Helper()
	resp := maintenanceRequest(t, j.app, http.MethodPost,
		maintenanceRegistrationsPath+j.currentApp+"/submit", testTokenApplicant1,
		map[string]any{"revision": 1}, http.StatusOK)
	app := maintenanceDecodeApplication(t, resp)
	if app.State != "held" || len(app.Holds) != 1 || app.Holds[0] != "registry_check_inconclusive" {
		t.Fatalf("held address application = %+v", app)
	}
	j.assertTierTwoRoute(t, app.TierRouting)
	view := maintenanceOwnProfile(t, j.app)
	if view.Revision != 1 || len(view.Profile.Addresses) != 1 ||
		maintenanceValue(view.Profile.Addresses[0].FirstLine) != maintenanceInitialAddress {
		t.Fatalf("own profile while held = %+v", view)
	}
}

func (j *addressJourney) approveWithoutEvidence(t *testing.T) {
	t.Helper()
	resp := maintenanceRequest(t, j.app, http.MethodPost,
		maintenanceRegistrationsPath+j.currentApp+"/approve", testTokenCheckerA,
		map[string]any{"revision": 1}, http.StatusUnprocessableEntity)
	maintenanceRequireFieldProblem(t, resp, http.StatusUnprocessableEntity, api.FieldError{
		Pointer: "/evidence_references", Reason: "missing",
		Detail: "documentary evidence is required for independent review",
	})
	view := maintenanceOwnProfile(t, j.app)
	if view.Revision != 1 || maintenanceValue(view.Profile.Addresses[0].FirstLine) != maintenanceInitialAddress {
		t.Fatalf("own profile after refused approval = %+v", view)
	}
}

func (j *addressJourney) approveWithEvidence(t *testing.T) {
	t.Helper()
	resp := maintenanceRequest(t, j.app, http.MethodPost,
		maintenanceRegistrationsPath+j.currentApp+"/approve", testTokenCheckerA,
		map[string]any{"revision": 1, "evidence_references": []string{"ADDRPROOF123"}}, http.StatusOK)
	app := maintenanceDecodeApplication(t, resp)
	if app.State != "completed" || len(app.Holds) != 0 {
		t.Fatalf("completed address application = %+v", app)
	}
	j.assertTierTwoRoute(t, app.TierRouting)
	route := app.TierRouting
	if route.ClearanceSource != "independent_review" || route.ClearedBy != "principal-checker-a" ||
		route.Reviewer != "principal-checker-a" || len(route.ReviewEvidence) != 1 ||
		route.ReviewEvidence[0] != "ADDRPROOF123" {
		t.Fatalf("tier 2 clear route = %+v", route)
	}
	view := maintenanceOwnProfile(t, j.app)
	if view.Revision != 2 || len(view.Profile.Addresses) != 1 ||
		maintenanceValue(view.Profile.Addresses[0].FirstLine) != maintenanceNewAddress {
		t.Fatalf("own profile after address approval = %+v", view)
	}
}

// disableRegistryGrant is a test-only pack setting, not shipped configuration.
// The shipped example registry always approves a change, so disabling its
// grant makes the production wiring's Tier 2 registry check inconclusive and
// exercises the held branch.
func disableRegistryGrant(pack *countrypack.Pack) {
	for i := range pack.Grants {
		if pack.Grants[i].Recipient == "registry" && pack.Grants[i].Purpose == "verify change" {
			pack.Grants[i].Enabled = false
		}
	}
}

// TestJ34AddressChangeJourneyThroughHTTP changes an address over real HTTP on
// the production wiring with the test-pack registry grant disabled. The old
// address stays in force while the change is held, approval without evidence
// is refused naming the field, and an independent reviewer with evidence
// applies the new address.
func TestJ34AddressChangeJourneyThroughHTTP(t *testing.T) {
	t.Parallel()
	j := &addressJourney{app: startAppWithPack(t, newTestDatabase(t, "maint-address").url, disableRegistryGrant)}
	j.tp = maintenanceRegisterApprovedIndividual(t, j.app)
	held := addressJourneyState{
		revision: 1, address: maintenanceInitialAddress, versions: 1, appState: "held",
		holds: "registry_check_inconclusive", tier: 2, outcome: "blocked",
	}
	steps := []maintenanceStep[addressJourneyState]{
		{
			name: "the taxpayer opens an address change request", act: j.open,
			want: addressJourneyState{revision: 1, address: maintenanceInitialAddress, versions: 1, appState: "draft"},
		},
		{name: "the address change is held and the old address stays in force", act: j.submitHeld, want: held},
		{
			name: "approval without evidence is refused and leaves the old address",
			act:  j.approveWithoutEvidence, want: held,
		},
		{
			name: "an independent reviewer with evidence approves and applies the address",
			act:  j.approveWithEvidence,
			want: addressJourneyState{
				revision: 2, address: maintenanceNewAddress, versions: 2, appState: "completed",
				tier: 2, outcome: "blocked", clearance: "independent_review",
				clearedBy: "principal-checker-a", reviewer: "principal-checker-a",
				reviewEvidence: "ADDRPROOF123",
			},
		},
	}
	maintenanceRunSteps(t, j.snapshot, steps)
}

type bankJourneyState struct {
	revision      int
	bank          string
	versions      int
	appState      string
	holds         string
	tier          int
	drivers       string
	bankChanged   bool
	refundsHeld   int
	stepUp        string
	evidence      string
	refundPayouts int
	vatActive     int
}

type bankJourney struct {
	app        *app
	tp         maintenanceTaxpayer
	currentApp string
}

func (j *bankJourney) snapshot(t *testing.T) bankJourneyState {
	t.Helper()
	return bankJourneyState{
		revision: maintenanceInt(t, j.app, `SELECT revision FROM party WHERE reference = $1`, j.tp.party),
		bank: maintenanceText(t, j.app,
			`SELECT COALESCE(profile->>'bank_reference', '') FROM party_profile_version
			 WHERE party = $1 ORDER BY revision DESC LIMIT 1`, j.tp.party),
		versions: maintenanceInt(t, j.app, `SELECT count(*) FROM party_profile_version WHERE party = $1`, j.tp.party),
		appState: maintenanceText(t, j.app, `SELECT state FROM party_application WHERE reference = $1`, j.currentApp),
		holds: maintenanceText(t, j.app,
			`SELECT array_to_string(holds, ',') FROM party_application WHERE reference = $1`, j.currentApp),
		tier: maintenanceInt(t, j.app,
			`SELECT COALESCE((SELECT tier FROM amendment_tier_route WHERE application = $1), 0)`, j.currentApp),
		drivers: maintenanceText(t, j.app,
			`SELECT COALESCE((SELECT array_to_string(driver_fields, ',') FROM amendment_tier_route
			 WHERE application = $1), '')`, j.currentApp),
		bankChanged: maintenanceBool(t, j.app,
			`SELECT COALESCE((SELECT bank_details_changed FROM amendment_tier_route
			 WHERE application = $1), false)`, j.currentApp),
		refundsHeld: maintenanceInt(t, j.app,
			`SELECT COALESCE((SELECT refunds_held FROM amendment_tier_route
			 WHERE application = $1), 0)`, j.currentApp),
		stepUp: maintenanceText(t, j.app,
			`SELECT COALESCE((SELECT CASE WHEN step_up_reference <> '' THEN 'set' ELSE '' END
			 FROM amendment_tier_route WHERE application = $1), '')`, j.currentApp),
		evidence: maintenanceText(t, j.app,
			`SELECT COALESCE((SELECT array_to_string(evidence_references, ',')
			 FROM amendment_tier_route WHERE application = $1), '')`, j.currentApp),
		refundPayouts: maintenanceInt(t, j.app, `SELECT count(*) FROM refund_payout WHERE taxpayer = $1`, j.tp.taxpayer),
		vatActive: maintenanceInt(t, j.app,
			`SELECT count(*) FROM type_registration
			 WHERE taxpayer = $1 AND type = 'vat' AND state = 'active'`, j.tp.taxpayer),
	}
}

func (j *bankJourney) openBankChange(t *testing.T) {
	t.Helper()
	profile := maintenanceProfile()
	profile["bank_reference"] = maintenanceNewBank
	draft := maintenanceCreateAmendment(t, j.app, profile)
	j.currentApp = draft.Reference
}

func (j *bankJourney) assertTierThreeRoute(t *testing.T, route *maintenanceRouting) {
	t.Helper()
	if route == nil || route.Tier != 3 || !route.BankDetailsChanged || route.RefundsHeld != 0 ||
		route.StepUpReference == "" || len(route.EvidenceReferences) != 1 ||
		route.EvidenceReferences[0] != "BANKPROOF12345" ||
		len(route.DriverFields) != 1 || route.DriverFields[0] != maintenanceBankPath ||
		route.FieldTiers[maintenanceBankPath] != 3 {
		t.Fatalf("tier 3 route = %+v", route)
	}
}

func (j *bankJourney) submitBankChange(t *testing.T) {
	t.Helper()
	resp := maintenanceRequest(t, j.app, http.MethodPost,
		maintenanceRegistrationsPath+j.currentApp+"/submit", testTokenApplicant1,
		map[string]any{
			"revision": 1, "step_up_proof": "step-up-proof-123",
			"evidence_references": []string{"BANKPROOF12345"},
		}, http.StatusOK)
	app := maintenanceDecodeApplication(t, resp)
	if app.State != "submitted" || len(app.Holds) != 0 {
		t.Fatalf("submitted bank application = %+v", app)
	}
	j.assertTierThreeRoute(t, app.TierRouting)
	view := maintenanceOwnProfile(t, j.app)
	if view.Revision != 1 || maintenanceValue(view.Profile.BankReference) != maintenanceInitialBank {
		t.Fatalf("own profile while pending = %+v", view)
	}
}

func (j *bankJourney) selfApprove(t *testing.T) {
	t.Helper()
	resp := maintenanceRequest(t, j.app, http.MethodPost,
		maintenanceRegistrationsPath+j.currentApp+"/approve", testTokenApplicant1,
		map[string]any{"revision": 1}, http.StatusForbidden)
	problem := maintenanceDecodeProblem(t, resp, http.StatusForbidden)
	if problem.Detail != "forbidden" {
		t.Fatalf("self approval problem = %+v", problem)
	}
	view := maintenanceOwnProfile(t, j.app)
	if view.Revision != 1 || maintenanceValue(view.Profile.BankReference) != maintenanceInitialBank {
		t.Fatalf("own profile after refused self approval = %+v", view)
	}
}

func (j *bankJourney) checkerApprove(t *testing.T) {
	t.Helper()
	resp := maintenanceRequest(t, j.app, http.MethodPost,
		maintenanceRegistrationsPath+j.currentApp+"/approve", testTokenCheckerA,
		map[string]any{"revision": 1}, http.StatusOK)
	app := maintenanceDecodeApplication(t, resp)
	if app.State != "completed" || len(app.Holds) != 0 {
		t.Fatalf("completed bank application = %+v", app)
	}
	j.assertTierThreeRoute(t, app.TierRouting)
	view := maintenanceOwnProfile(t, j.app)
	if view.Revision != 2 || maintenanceValue(view.Profile.BankReference) != maintenanceNewBank {
		t.Fatalf("own profile after bank approval = %+v", view)
	}
	for revision, want := range map[int]string{1: maintenanceInitialBank, 2: maintenanceNewBank} {
		got := maintenanceText(t, j.app,
			`SELECT COALESCE(profile->>'bank_reference', '') FROM party_profile_version
			 WHERE party = $1 AND revision = $2`, j.tp.party, revision)
		if got != want {
			t.Fatalf("profile revision %d bank = %q, want %q", revision, got, want)
		}
	}
}

func (j *bankJourney) removeBankReference(t *testing.T) {
	t.Helper()
	profile := maintenanceProfile()
	delete(profile, "bank_reference")
	draft := maintenanceCreateAmendment(t, j.app, profile)
	j.currentApp = draft.Reference
	resp := maintenanceRequest(t, j.app, http.MethodPost,
		maintenanceRegistrationsPath+j.currentApp+"/submit", testTokenApplicant1,
		map[string]any{
			"revision": 1, "step_up_proof": "step-up-proof-123",
			"evidence_references": []string{"BANKPROOF12345"},
		}, http.StatusConflict)
	journeyConflict(t, "remove bank reference", resp, "/profile/bank_reference", "bank_account_in_use")
	view := maintenanceOwnProfile(t, j.app)
	if view.Revision != 2 || maintenanceValue(view.Profile.BankReference) != maintenanceNewBank {
		t.Fatalf("own profile after refused removal = %+v", view)
	}
}

func (j *bankJourney) unverifiedReplacement(t *testing.T) {
	t.Helper()
	profile := maintenanceProfile()
	profile["bank_reference"] = maintenanceBadBank
	draft := maintenanceCreateAmendment(t, j.app, profile)
	j.currentApp = draft.Reference
	submitted := maintenanceRequest(t, j.app, http.MethodPost,
		maintenanceRegistrationsPath+j.currentApp+"/submit", testTokenApplicant1,
		map[string]any{
			"revision": 1, "step_up_proof": "step-up-proof-123",
			"evidence_references": []string{"BANKPROOF12345"},
		}, http.StatusOK)
	app := maintenanceDecodeApplication(t, submitted)
	if app.State != "held" || len(app.Holds) != 1 || app.Holds[0] != "bank_verification_pending" {
		t.Fatalf("unverified bank application = %+v", app)
	}
	resp := maintenanceRequest(t, j.app, http.MethodPost,
		maintenanceRegistrationsPath+j.currentApp+"/approve", testTokenCheckerA,
		map[string]any{"revision": 1}, http.StatusConflict)
	journeyConflict(t, "approve unverified replacement", resp, "/state", "application_state_refused")
	view := maintenanceOwnProfile(t, j.app)
	if view.Revision != 2 || maintenanceValue(view.Profile.BankReference) != maintenanceNewBank {
		t.Fatalf("own profile after unverified replacement refusal = %+v", view)
	}
}

// TestJ35BankChangeJourneyThroughHTTP changes, approves and refuses bank
// changes over real HTTP on the production wiring. The taxpayer has an active
// VAT registration before the bank journey starts. No refund payout exists
// because no route creates one; the route reports zero refunds held.
func TestJ35BankChangeJourneyThroughHTTP(t *testing.T) {
	t.Parallel()
	j := &bankJourney{app: startApp(t, newTestDatabase(t, "maint-bank").url)}
	j.tp = maintenanceRegisterApprovedIndividual(t, j.app)
	maintenanceActivateVAT(t, j.app, j.tp)
	submitted := bankJourneyState{
		revision: 1, bank: maintenanceInitialBank, versions: 1, appState: "submitted",
		tier: 3, drivers: maintenanceBankPath, bankChanged: true, refundsHeld: 0,
		stepUp: "set", evidence: "BANKPROOF12345", vatActive: 1,
	}
	steps := []maintenanceStep[bankJourneyState]{
		{
			name: "the taxpayer opens a bank change with a new reference", act: j.openBankChange,
			want: bankJourneyState{
				revision: 1, bank: maintenanceInitialBank, versions: 1, appState: "draft", vatActive: 1,
			},
		},
		{
			name: "the bank change is submitted with step-up proof and evidence and zero refunds held",
			act:  j.submitBankChange, want: submitted,
		},
		{name: "the owner cannot approve their own bank change", act: j.selfApprove, want: submitted},
		{
			name: "an independent checker approves the bank change and the prior account stays in history",
			act:  j.checkerApprove,
			want: bankJourneyState{
				revision: 2, bank: maintenanceNewBank, versions: 2, appState: "completed",
				tier: 3, drivers: maintenanceBankPath, bankChanged: true, refundsHeld: 0,
				stepUp: "set", evidence: "BANKPROOF12345", vatActive: 1,
			},
		},
		{
			name: "removing the bank reference is refused while VAT is active", act: j.removeBankReference,
			want: bankJourneyState{
				revision: 2, bank: maintenanceNewBank, versions: 2, appState: "draft", vatActive: 1,
			},
		},
		{
			name: "an unverified replacement is held and approval is refused", act: j.unverifiedReplacement,
			want: bankJourneyState{
				revision: 2, bank: maintenanceNewBank, versions: 2, appState: "held",
				holds: "bank_verification_pending", tier: 3, drivers: maintenanceBankPath,
				bankChanged: true, refundsHeld: 0, stepUp: "set", evidence: "BANKPROOF12345", vatActive: 1,
			},
		},
	}
	maintenanceRunSteps(t, j.snapshot, steps)
}
