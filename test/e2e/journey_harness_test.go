package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
)

// approvedTaxpayer is the identity and live VAT registration a journey carries
// forward after the shared registration setup.
type approvedTaxpayer struct {
	Application applicationResponse
	Reference   string
	Party       string
	TIN         string
	VAT         typeRegistration
}

// registrationSetup selects the draft, applicant and checker a journey needs
// for its opening taxpayer. Empty fields use the standard individual registered
// by applicant-1 and approved by checker-a in office A.
type registrationSetup struct {
	Kind      string
	Applicant string
	Checker   string
	Profile   map[string]any
}

func journeyCall(t *testing.T, a *app, step, method, path, token, body string) httpResult {
	t.Helper()
	resp, err := a.do(t.Context(), method, path, token, body, "")
	if err != nil {
		t.Fatalf("%s: %v", step, err)
	}
	return resp
}

func journeyStepRequest(t *testing.T, a *app, step, method, path, token string, body any) httpResult {
	t.Helper()
	raw := ""
	if body != nil {
		encoded, err := encodeBody(body)
		if err != nil {
			t.Fatalf("%s: encode body: %v", step, err)
		}
		raw = encoded
	}
	return journeyCall(t, a, step, method, path, token, raw)
}

func journeyDecodeResponse[T any](t *testing.T, step string, resp httpResult, want int) T {
	t.Helper()
	journeyStatus(t, step, resp, want)
	var out T
	journeyDecode(t, step, resp, &out)
	return out
}

func journeyProblemResponse(t *testing.T, step string, resp httpResult, want int) api.Problem {
	t.Helper()
	journeyProblem(t, step, resp, want)
	var problem api.Problem
	journeyDecode(t, step, resp, &problem)
	return problem
}

func journeyAssertIssue(t *testing.T, step string, resp httpResult, pointer, reason, detail string) {
	t.Helper()
	problem := journeyProblemResponse(t, step, resp, http.StatusUnprocessableEntity)
	for _, issue := range problem.Errors {
		if issue.Pointer == pointer && issue.Reason == reason && issue.Detail != "" &&
			(detail == "" || strings.Contains(issue.Detail, detail)) {
			return
		}
	}
	t.Fatalf("%s: errors = %+v, want %s %s containing %q", step, problem.Errors, pointer, reason, detail)
}

func journeyScalar(t *testing.T, a *app, query string, args ...any) string {
	t.Helper()
	var value string
	if err := a.store.QueryRow(t.Context(), query, args...).Scan(&value); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return value
}

func journeyCount(t *testing.T, a *app, query string, args ...any) int64 {
	t.Helper()
	var value int64
	if err := a.store.QueryRow(t.Context(), query, args...).Scan(&value); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return value
}

func journeyWait(t *testing.T, what string, check func() (bool, error)) {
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

type journeyDueWorkStep struct {
	Stage     string `json:"stage"`
	Kind      string `json:"kind"`
	Target    string `json:"target"`
	Reference string `json:"reference"`
}

type journeyDueWork struct {
	Date             string               `json:"date"`
	ExpiredPassCount int                  `json:"expired_pass_count"`
	ActivatedCount   int                  `json:"activated_count"`
	BlockedCount     int                  `json:"blocked_count"`
	Order            []journeyDueWorkStep `json:"order"`
}

func journeyStatus(t *testing.T, step string, resp httpResult, want int) {
	t.Helper()
	if err := expectStatus(step, resp, want); err != nil {
		t.Fatal(err)
	}
}

func journeyDecode(t *testing.T, step string, resp httpResult, out any) {
	t.Helper()
	if err := decodeBody(step, resp, out); err != nil {
		t.Fatal(err)
	}
}

func journeyProblem(t *testing.T, step string, resp httpResult, want int) {
	t.Helper()
	if err := checkProblem(step, resp, want); err != nil {
		t.Fatal(err)
	}
}

func journeyConflict(t *testing.T, step string, resp httpResult, pointer, reason string) {
	t.Helper()
	if err := checkConflictProblem(step, resp, pointer, reason); err != nil {
		t.Fatal(err)
	}
}

func checkConflictProblem(step string, resp httpResult, pointer, reason string) error {
	if err := checkProblem(step, resp, http.StatusConflict); err != nil {
		return err
	}
	var problem struct {
		Errors []api.FieldError `json:"errors"`
	}
	if err := json.Unmarshal(resp.Body, &problem); err != nil {
		return fmt.Errorf("%s: decode conflict problem: %w", step, err)
	}
	for _, issue := range problem.Errors {
		if issue.Pointer == pointer && issue.Reason == reason && strings.TrimSpace(issue.Detail) != "" {
			return nil
		}
	}
	return fmt.Errorf("%s: conflict errors = %+v, want %s %s with safe detail", step, problem.Errors, pointer, reason)
}

func journeyBody(t *testing.T, step string, value any) string {
	t.Helper()
	body, err := encodeBody(value)
	if err != nil {
		t.Fatalf("%s: encode body: %v", step, err)
	}
	return body
}

func setupDefaults(setup registrationSetup) registrationSetup {
	if setup.Kind == "" {
		setup.Kind = "individual"
	}
	if setup.Applicant == "" {
		setup.Applicant = testTokenApplicant1
	}
	if setup.Checker == "" {
		setup.Checker = testTokenCheckerA
	}
	if setup.Profile == nil {
		if setup.Kind == "organisation" {
			setup.Profile = validOrganisationProfile()
		} else {
			setup.Profile = validIndividualProfile()
		}
	}
	return setup
}

// attachTurnoverProof uploads and verifies the turnover proof a later VAT
// request relies on, using the same draft evidence routes a taxpayer uses.
func attachTurnoverProof(t *testing.T, a *app, setup registrationSetup, reference string) {
	t.Helper()
	path := "/api/v1/parties/drafts/" + reference + "/evidence"
	uploadBody := journeyBody(t, "attach turnover proof", map[string]any{
		"revision":   1,
		"reference":  "TURNOVERPROOF",
		"media_type": "application/pdf",
		"content":    []byte("%PDF-1.7\nscan\n%%EOF"),
	})
	uploaded := journeyCall(t, a, "attach turnover proof", http.MethodPost, path, setup.Applicant, uploadBody)
	journeyStatus(t, "attach turnover proof", uploaded, http.StatusCreated)
	verify := journeyCall(t, a, "verify turnover proof", http.MethodPost, path+"/TURNOVERPROOF", setup.Checker,
		journeyBody(t, "verify turnover proof", map[string]any{"revision": 1, "version": 1, "action": "verify"}))
	journeyStatus(t, "verify turnover proof", verify, http.StatusOK)
}

// registerAndApproveTaxpayer drives a full registration from draft through
// submission to independent approval using only the production routes, then
// checks the completed application and the stored taxpayer row.
func registerAndApproveTaxpayer(t *testing.T, a *app, setup registrationSetup) approvedTaxpayer {
	t.Helper()
	setup = setupDefaults(setup)
	today := a.clock.Now().UTC().Format(time.DateOnly)

	body, err := draftBody(setup.Kind, "full", setup.Profile)
	if err != nil {
		t.Fatalf("encode registration draft: %v", err)
	}
	created := journeyCall(t, a, "create registration draft", http.MethodPost, "/api/v1/parties/drafts", setup.Applicant, body)
	journeyStatus(t, "create registration draft", created, http.StatusCreated)
	var draft draftResponse
	journeyDecode(t, "create registration draft", created, &draft)
	if draft.Reference == "" || draft.State != "draft" || draft.Revision != 1 || draft.Office == "" {
		t.Fatalf("create registration draft = %+v, want a draft at revision 1", draft)
	}
	attachTurnoverProof(t, a, setup, draft.Reference)

	submitted := journeyCall(t, a, "submit registration", http.MethodPost,
		"/api/v1/registrations/"+draft.Reference+"/submit", setup.Applicant,
		journeyBody(t, "submit registration", map[string]any{"revision": draft.Revision}))
	journeyStatus(t, "submit registration", submitted, http.StatusOK)
	var pending applicationResponse
	journeyDecode(t, "submit registration", submitted, &pending)
	if pending.Reference != draft.Reference || pending.State != "submitted" || pending.Revision != draft.Revision {
		t.Fatalf("submitted registration = %+v, want submitted %s at revision %d", pending, draft.Reference, draft.Revision)
	}

	approved := journeyCall(t, a, "approve registration", http.MethodPost,
		"/api/v1/registrations/"+draft.Reference+"/approve", setup.Checker, mustApprove(pending.Revision))
	journeyStatus(t, "approve registration", approved, http.StatusOK)
	var completed applicationResponse
	journeyDecode(t, "approve registration", approved, &completed)
	if completed.Reference != draft.Reference || completed.State != "completed" ||
		completed.Party == "" || completed.Taxpayer == nil || completed.Taxpayer.TIN == "" ||
		completed.Taxpayer.Status != "active" || completed.Taxpayer.RegisteredOn != today {
		t.Fatalf("approved registration = %+v, want an active taxpayer registered on %s", completed, today)
	}
	if got := readJSONString(t, a.store, `SELECT state FROM party_application WHERE reference = $1`, draft.Reference); got != "completed" {
		t.Fatalf("stored application state = %q, want completed", got)
	}
	if got := readJSONString(t, a.store, `SELECT status FROM taxpayer WHERE tin = $1`, completed.Taxpayer.TIN); got != "active" {
		t.Fatalf("stored taxpayer status = %q, want active", got)
	}
	return approvedTaxpayer{
		Application: completed,
		Reference:   draft.Reference,
		Party:       completed.Party,
		TIN:         completed.Taxpayer.TIN,
	}
}

// activateVAT requests VAT from the taxpayer's owner and approves it through
// the production routes on the app clock's current day, so the registration is
// active immediately.
func activateVAT(t *testing.T, a *app, fx approvedTaxpayer, applicant, checker string) typeRegistration {
	t.Helper()
	if applicant == "" {
		applicant = testTokenApplicant1
	}
	if checker == "" {
		checker = testTokenCheckerA
	}
	today := a.clock.Now().UTC().Format(time.DateOnly)
	requestBody := journeyBody(t, "request VAT", map[string]any{
		"selections": []any{map[string]any{"type": "vat", "requested_start": today, "voluntary": true}},
	})
	requested := journeyCall(t, a, "request VAT", http.MethodPost,
		"/api/v1/taxpayers/"+fx.TIN+"/tax-types", applicant, requestBody)
	journeyStatus(t, "request VAT", requested, http.StatusOK)
	var batch typeRegistrationBatch
	journeyDecode(t, "request VAT", requested, &batch)
	if batch.TIN != fx.TIN || len(batch.Registrations) != 1 ||
		batch.Registrations[0].Type != "vat" || batch.Registrations[0].State != "pending" ||
		batch.Registrations[0].Reference == "" {
		t.Fatalf("requested VAT batch = %+v, want one pending VAT registration", batch)
	}
	pending := batch.Registrations[0]

	approved := journeyCall(t, a, "approve VAT", http.MethodPost,
		"/api/v1/taxpayers/"+fx.TIN+"/tax-types/"+pending.Reference+"/approve",
		checker, mustApprove(1))
	journeyStatus(t, "approve VAT", approved, http.StatusOK)
	var vat typeRegistration
	journeyDecode(t, "approve VAT", approved, &vat)
	if vat.Reference != pending.Reference || vat.Type != "vat" || vat.State != "active" ||
		vat.EffectiveStart != today {
		t.Fatalf("approved VAT = %+v, want active vat from %s", vat, today)
	}
	if got := readJSONString(t, a.store, `SELECT state FROM type_registration WHERE reference = $1`, vat.Reference); got != "active" {
		t.Fatalf("stored VAT state = %q, want active", got)
	}
	if got := readJSONString(t, a.store,
		`SELECT COALESCE(to_char(effective_start, 'YYYY-MM-DD'), '') FROM type_registration WHERE reference = $1`,
		vat.Reference); got != today {
		t.Fatalf("stored VAT effective start = %q, want %s", got, today)
	}
	return vat
}

// registerTaxpayerWithVAT creates, submits and approves a full registration
// and then activates VAT on it through the production routes.
func registerTaxpayerWithVAT(t *testing.T, a *app, setup registrationSetup) approvedTaxpayer {
	t.Helper()
	setup = setupDefaults(setup)
	fx := registerAndApproveTaxpayer(t, a, setup)
	fx.VAT = activateVAT(t, a, fx, setup.Applicant, setup.Checker)
	return fx
}

func assertActiveVATMembership(t *testing.T, a *app, fx approvedTaxpayer, reader string) {
	t.Helper()
	today := a.clock.Now().UTC().Format(time.DateOnly)
	resp := journeyCall(t, a, "dated membership", http.MethodGet,
		"/api/v1/taxpayers/"+fx.TIN+"/membership?date="+today, reader, "")
	journeyStatus(t, "dated membership", resp, http.StatusOK)
	var registrations []typeRegistration
	journeyDecode(t, "dated membership", resp, &registrations)
	if len(registrations) != 1 || registrations[0].Reference != fx.VAT.Reference ||
		registrations[0].Type != "vat" || registrations[0].State != "active" ||
		registrations[0].EffectiveStart != today {
		t.Fatalf("dated membership = %+v, want active VAT %s", registrations, fx.VAT.Reference)
	}
	status := journeyCall(t, a, "taxpayer status", http.MethodGet,
		"/api/v1/taxpayers/"+fx.TIN+"/status", reader, "")
	journeyStatus(t, "taxpayer status", status, http.StatusOK)
	var view statusView
	journeyDecode(t, "taxpayer status", status, &view)
	if view.TIN != fx.TIN || view.Status != "active" {
		t.Fatalf("taxpayer status = %+v, want active %s", view, fx.TIN)
	}
}

func TestHarnessRegisterApproveTaxpayerAndActivateVAT(t *testing.T) {
	t.Parallel()
	a := startApp(t, newTestDatabase(t, "harnessvat").url)
	fx := registerTaxpayerWithVAT(t, a, registrationSetup{})
	if fx.Reference == "" || fx.Party == "" || fx.TIN == "" || fx.VAT.Reference == "" {
		t.Fatalf("taxpayer fixture = %+v", fx)
	}
	assertActiveVATMembership(t, a, fx, testTokenApplicant1)
}

func TestHarnessRegisterApprovedOrganisationWithVAT(t *testing.T) {
	t.Parallel()
	a := startApp(t, newTestDatabase(t, "harnessvatorg").url)
	fx := registerTaxpayerWithVAT(t, a, registrationSetup{Kind: "organisation", Applicant: testTokenApplicant2})
	assertActiveVATMembership(t, a, fx, testTokenApplicant2)
}

func TestHarnessClockMovesForHTTPServerAndServices(t *testing.T) {
	t.Parallel()
	a := startApp(t, newTestDatabase(t, "harnessclock").url)

	before := journeyCall(t, a, "healthz before", http.MethodGet, "/healthz", "", "")
	journeyStatus(t, "healthz before", before, http.StatusOK)
	var health struct {
		Time string `json:"time"`
	}
	journeyDecode(t, "healthz before", before, &health)
	if health.Time != testInstant.Format(time.RFC3339) {
		t.Fatalf("healthz time before = %q, want %s", health.Time, testInstant.Format(time.RFC3339))
	}

	moved := testInstant.Add(72 * time.Hour)
	a.clock.Set(moved)

	after := journeyCall(t, a, "healthz after", http.MethodGet, "/healthz", "", "")
	journeyStatus(t, "healthz after", after, http.StatusOK)
	journeyDecode(t, "healthz after", after, &health)
	if health.Time != moved.Format(time.RFC3339) {
		t.Fatalf("healthz time after = %q, want %s", health.Time, moved.Format(time.RFC3339))
	}

	due := journeyCall(t, a, "due work", http.MethodPost, "/api/v1/due-work", testTokenService, "{}")
	journeyStatus(t, "due work", due, http.StatusOK)
	var result struct {
		Date string `json:"date"`
	}
	journeyDecode(t, "due work", due, &result)
	if result.Date != moved.Format(time.DateOnly) {
		t.Fatalf("due work date = %q, want %s", result.Date, moved.Format(time.DateOnly))
	}
}

func TestHarnessOfficeBPrincipalsActThroughRoutes(t *testing.T) {
	t.Parallel()
	a := startApp(t, newTestDatabase(t, "harnessofficeb").url)

	profile := validIndividualProfile()
	profile["addresses"] = []any{map[string]any{
		"use": "physical", "first_line": "3 North Road", "locality": "Town",
		"region": "SOUTH", "postal_code": "54321", "country": "HOME",
	}}
	body, err := draftBody("individual", "full", profile)
	if err != nil {
		t.Fatalf("encode office B draft: %v", err)
	}
	created := journeyCall(t, a, "create office B draft", http.MethodPost, "/api/v1/parties/drafts", testTokenMakerB, body)
	journeyStatus(t, "create office B draft", created, http.StatusCreated)
	var draft draftResponse
	journeyDecode(t, "create office B draft", created, &draft)
	if draft.Reference == "" || draft.Office != "B" || draft.Maker != "principal-maker-b" {
		t.Fatalf("office B draft = %+v, want maker-b in office B", draft)
	}

	submitted := journeyCall(t, a, "submit office B draft", http.MethodPost,
		"/api/v1/registrations/"+draft.Reference+"/submit", testTokenMakerB,
		journeyBody(t, "submit office B draft", map[string]any{"revision": 1}))
	journeyStatus(t, "submit office B draft", submitted, http.StatusOK)
	var application applicationResponse
	journeyDecode(t, "submit office B draft", submitted, &application)
	if application.State != "submitted" || application.Office != "B" || application.Maker != "principal-maker-b" {
		t.Fatalf("office B application = %+v holds=%v, want submitted by maker-b in office B", application, application.Holds)
	}

	wrongOffice := journeyCall(t, a, "office A checker reads office B", http.MethodGet,
		"/api/v1/registrations/"+draft.Reference, testTokenCheckerA, "")
	journeyProblem(t, "office A checker reads office B", wrongOffice, http.StatusNotFound)

	claimed := journeyCall(t, a, "office B checker claims", http.MethodPost,
		"/api/v1/registrations/"+draft.Reference+"/claim", testTokenCheckerB,
		journeyBody(t, "office B checker claims", map[string]any{"revision": 1}))
	journeyStatus(t, "office B checker claims", claimed, http.StatusOK)
	var claimedApp applicationResponse
	journeyDecode(t, "office B checker claims", claimed, &claimedApp)
	if claimedApp.Claimant != "principal-checker-b" {
		t.Fatalf("claimed application = %+v, want claimant principal-checker-b", claimedApp)
	}

	released := journeyCall(t, a, "office B supervisor releases", http.MethodPost,
		"/api/v1/registrations/"+draft.Reference+"/release", testTokenSupervisorB,
		journeyBody(t, "office B supervisor releases", map[string]any{"revision": 1}))
	journeyStatus(t, "office B supervisor releases", released, http.StatusOK)
	var releasedApp applicationResponse
	journeyDecode(t, "office B supervisor releases", released, &releasedApp)
	if releasedApp.Claimant != "" {
		t.Fatalf("released application = %+v, want no claimant", releasedApp)
	}

	approved := journeyCall(t, a, "office B checker approves", http.MethodPost,
		"/api/v1/registrations/"+draft.Reference+"/approve", testTokenCheckerB,
		journeyBody(t, "office B checker approves", map[string]any{"revision": 1}))
	journeyStatus(t, "office B checker approves", approved, http.StatusOK)
	var completed applicationResponse
	journeyDecode(t, "office B checker approves", approved, &completed)
	if completed.State != "completed" || completed.Taxpayer == nil ||
		completed.Taxpayer.Status != "active" || completed.Taxpayer.TIN == "" {
		t.Fatalf("approved office B application = %+v, want completed active taxpayer", completed)
	}
}

func TestHarnessLegalOfficerPrincipalReadsLegalQueue(t *testing.T) {
	t.Parallel()
	a := startApp(t, newTestDatabase(t, "harnesslegal").url)

	queue := journeyCall(t, a, "legal officer queue", http.MethodGet,
		"/api/v1/legal-referrals/review-queue", testTokenLegalOfficer, "")
	journeyStatus(t, "legal officer queue", queue, http.StatusOK)
	var referrals []json.RawMessage
	journeyDecode(t, "legal officer queue", queue, &referrals)
	if len(referrals) != 0 {
		t.Fatalf("legal officer queue = %s, want an empty queue", string(queue.Body))
	}

	refused := journeyCall(t, a, "supervisor reads legal queue", http.MethodGet,
		"/api/v1/legal-referrals/review-queue", testTokenCheckerA, "")
	journeyProblem(t, "supervisor reads legal queue", refused, http.StatusForbidden)
}
