package e2e

import (
	"bytes"
	"fmt"
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

const j53ValidityPath = "/api/v1/public/validity?number="

type j53TaxType struct {
	Reference      string `json:"reference"`
	Taxpayer       string `json:"taxpayer"`
	Type           string `json:"type"`
	State          string `json:"state"`
	FIN            string `json:"fin"`
	EffectiveStart string `json:"effective_start"`
}

type j53Validity struct {
	Valid      bool   `json:"valid"`
	Status     string `json:"status"`
	Name       string `json:"name"`
	Effective  string `json:"effective_date"`
	Cessation  string `json:"cessation_date"`
	AnswerTime string `json:"answer_time"`
	Reference  string `json:"consultation_reference"`
}

type j53State struct {
	orgStatus        string
	individualStatus string
	vatState         string
	lookups          string
	refusals         int64
	leaks            int64
}

type j53Journey struct {
	t          *testing.T
	db         *testDatabase
	a          *app
	org        approvedTaxpayer
	individual approvedTaxpayer
	vatFIN     string
	unknownTIN string
	sensitive  []string
}

func TestJ53PublicChecksAndLookupPageJourney(t *testing.T) {
	t.Parallel()
	j := &j53Journey{t: t, db: newTestDatabase(t, "j53")}
	j.a = startApp(t, j.db.url)
	j.prepare()
	base := j.baseState()
	afterTIN := base
	afterTIN.lookups = "active"
	afterVAT := afterTIN
	afterVAT.lookups = "active,active"
	afterIndividual := afterVAT
	afterIndividual.lookups = "active,active,active"
	afterInvalid := afterIndividual
	afterInvalid.refusals = 1
	afterSuspension := afterInvalid
	afterSuspension.orgStatus = "suspended:1"
	afterSuspendedLookups := afterSuspension
	afterSuspendedLookups.lookups = "active,active,active,suspended,suspended"
	afterBrowser := afterSuspendedLookups
	afterBrowser.lookups = "active,active,active,suspended,suspended,active,suspended,inactive"

	steps := []struct {
		name string
		act  func()
		want j53State
	}{
		{"the public validity route answers an active business TIN", j.activeTIN, afterTIN},
		{"the public validity route answers an active VAT number", j.activeVAT, afterVAT},
		{"an individual TIN discloses only validity and status", j.individualTIN, afterIndividual},
		{"an invalid lookup number is refused naming the field without echoing it", j.invalidNumber, afterInvalid},
		{"a maker proposes suspension of the business and an independent checker approves", j.suspendBusiness, afterSuspension},
		{"suspended TIN and VAT number are answered invalid with the suspension status", j.suspendedLookups, afterSuspendedLookups},
		{"the lookup page shows an active, a suspended and an unknown number", j.browserLookups, afterBrowser},
	}
	for _, step := range steps {
		t.Logf("%s", step.name)
		step.act()
		if got := j.snapshot(); got != step.want {
			t.Fatalf("%s: state = %+v, want %+v", step.name, got, step.want)
		}
	}
}

func (j *j53Journey) prepare() {
	t, a := j.t, j.a
	j.org = registerTaxpayerWithVAT(t, a, registrationSetup{Kind: "organisation"})
	profile := validIndividualProfile()
	profile["contact"] = map[string]any{"email": "individual@example.test", "phone": "+12345679"}
	profile["addresses"] = []any{map[string]any{
		"use": "physical", "first_line": "2 Other Road", "locality": "Town",
		"region": "NORTH", "postal_code": "12345", "country": "HOME",
	}}
	j.individual = registerAndApproveTaxpayer(t, a, registrationSetup{Kind: "individual", Applicant: testTokenApplicant2, Profile: profile})
	types := journeyDecodeResponse[[]j53TaxType](t, "read tax types",
		journeyStepRequest(t, a, "read tax types", http.MethodGet, "/api/v1/taxpayers/"+j.org.TIN+"/tax-types", testTokenApplicant1, nil),
		http.StatusOK)
	for _, registration := range types {
		if registration.Type == "vat" && registration.State == "active" {
			j.vatFIN = registration.FIN
		}
	}
	if j.vatFIN == "" {
		t.Fatalf("active VAT registration missing FIN: %+v", types)
	}
	pack, err := countrypack.Default(a.clock)
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	tin, _, err := pack.TINRule().Issue(98765432)
	if err != nil || tin == "" || !pack.TINRule().ValidTIN(tin) {
		t.Fatalf("build unknown valid TIN: %q err=%v", tin, err)
	}
	j.unknownTIN = tin
	j.sensitive = []string{
		j.org.TIN, j.vatFIN, j.individual.TIN,
		"Example Holdings Ltd", "Ada Lovelace",
	}
}

func (j *j53Journey) baseState() j53State {
	return j53State{
		orgStatus:        j.statusOf(j.org.TIN),
		individualStatus: j.statusOf(j.individual.TIN),
		vatState:         journeyScalar(j.t, j.a, `SELECT state FROM type_registration WHERE taxpayer = (SELECT reference FROM taxpayer WHERE tin = $1) AND type = 'vat'`, j.org.TIN),
		lookups:          j.lookupAudits(),
	}
}

func (j *j53Journey) snapshot() j53State {
	return j53State{
		orgStatus:        j.statusOf(j.org.TIN),
		individualStatus: j.statusOf(j.individual.TIN),
		vatState:         journeyScalar(j.t, j.a, `SELECT state FROM type_registration WHERE taxpayer = (SELECT reference FROM taxpayer WHERE tin = $1) AND type = 'vat'`, j.org.TIN),
		lookups:          j.lookupAudits(),
		refusals:         journeyCount(j.t, j.a, `SELECT count(*) FROM audit_record WHERE target = 'public_validity' AND action = 'refusal' AND actor = 'anonymous'`),
		leaks:            j.leaks(),
	}
}

func (j *j53Journey) statusOf(tin string) string {
	return journeyScalar(j.t, j.a, `SELECT status || ':' || revision FROM taxpayer WHERE tin = $1`, tin)
}

func (j *j53Journey) lookupAudits() string {
	return journeyScalar(j.t, j.a,
		`SELECT COALESCE(string_agg(reason, ',' ORDER BY id), '')
		 FROM audit_record WHERE target = 'public_validity' AND action = 'protected_read' AND actor = 'anonymous'`)
}

func (j *j53Journey) leaks() int64 {
	var total int64
	for _, value := range j.sensitive {
		total += journeyCount(j.t, j.a,
			`SELECT (SELECT count(*) FROM audit_record a
			         WHERE a.target = 'public_validity' AND row_to_json(a)::text LIKE '%' || $1 || '%')
			      + (SELECT count(*) FROM history_record h
			         WHERE h.target = 'public_validity' AND row_to_json(h)::text LIKE '%' || $1 || '%')`, value)
	}
	return total
}

func (j *j53Journey) publicValidity(number string) j53Validity {
	t, a := j.t, j.a
	resp := journeyStepRequest(t, a, "public validity", http.MethodGet, j53ValidityPath+number, "", nil)
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("public validity cache control = %q, want no-store", resp.Header.Get("Cache-Control"))
	}
	return journeyDecodeResponse[j53Validity](t, "public validity", resp, http.StatusOK)
}

func (j *j53Journey) activeTIN() {
	t := j.t
	view := j.publicValidity(j.org.TIN)
	if !view.Valid || view.Status != "active" || view.Name != "Example Holdings Ltd" ||
		view.Effective != "2026-12-15" || view.AnswerTime != "2026-12-15T12:00:00Z" ||
		view.Reference == "" || view.Cessation != "" {
		t.Fatalf("active business TIN lookup = %+v", view)
	}
}

func (j *j53Journey) activeVAT() {
	t := j.t
	view := j.publicValidity(j.vatFIN)
	if !view.Valid || view.Status != "active" || view.Name != "Example Holdings Ltd" ||
		view.Effective != "2026-12-15" || view.AnswerTime != "2026-12-15T12:00:00Z" ||
		view.Reference == "" || view.Cessation != "" {
		t.Fatalf("active VAT lookup = %+v", view)
	}
}

func (j *j53Journey) individualTIN() {
	t := j.t
	resp := journeyStepRequest(t, j.a, "individual validity", http.MethodGet, j53ValidityPath+j.individual.TIN, "", nil)
	body := journeyDecodeResponse[map[string]any](t, "individual validity", resp, http.StatusOK)
	if len(body) != 2 || body["valid"] != true || body["status"] != "active" {
		t.Fatalf("individual lookup body = %v, want only valid=true and status=active", body)
	}
}

func (j *j53Journey) invalidNumber() {
	t := j.t
	resp := journeyStepRequest(t, j.a, "invalid public lookup", http.MethodGet, j53ValidityPath+"private", "", nil)
	journeyAssertIssue(t, "invalid public lookup", resp,
		"/number", "invalid", "Supply one TIN or VAT number.")
	if bytes.Contains(resp.Body, []byte("private")) {
		t.Fatalf("invalid lookup echoed the queried number: %s", resp.Body)
	}
}

func (j *j53Journey) suspendBusiness() {
	t, a := j.t, j.a
	resp := journeyStepRequest(t, a, "propose suspension", http.MethodPost,
		"/api/v1/taxpayers/"+j.org.TIN+"/status-requests", testTokenMakerA,
		map[string]any{"revision": 1, "proposed_state": "suspended", "reason": "temporary compliance suspension"})
	request := journeyDecodeResponse[statusRequestResponse](t, "propose suspension", resp, http.StatusOK)
	if request.Reference == "" || request.DecisionState != "pending" ||
		request.PreviousState != "active" || request.ProposedState != "suspended" {
		t.Fatalf("suspension proposal = %+v", request)
	}
	approved := journeyStepRequest(t, a, "approve suspension", http.MethodPost,
		"/api/v1/taxpayers/"+j.org.TIN+"/status-requests/"+request.Reference+"/approve", testTokenCheckerA,
		map[string]any{"revision": 1, "reason": "suspension verified"})
	view := journeyDecodeResponse[statusView](t, "approve suspension", approved, http.StatusOK)
	if view.TIN != j.org.TIN || view.Status != "suspended" {
		t.Fatalf("approved suspension = %+v, want suspended %s", view, j.org.TIN)
	}
}

func (j *j53Journey) suspendedLookups() {
	t := j.t
	tin := j.publicValidity(j.org.TIN)
	if tin.Valid || tin.Status != "suspended" || tin.Name != "Example Holdings Ltd" ||
		tin.Effective != "2026-12-15" || tin.AnswerTime == "" || tin.Reference == "" || tin.Cessation != "" {
		t.Fatalf("suspended TIN lookup = %+v", tin)
	}
	vat := j.publicValidity(j.vatFIN)
	if vat.Valid || vat.Status != "suspended" || vat.Name != "Example Holdings Ltd" ||
		vat.Effective != "2026-12-15" || vat.AnswerTime == "" || vat.Reference == "" || vat.Cessation != "" {
		t.Fatalf("suspended VAT lookup = %+v", vat)
	}
}

func (j *j53Journey) browserLookups() {
	t := j.t
	script := j53LookupScript(j.a.baseURL+"/lookup", j.individual.TIN, j.vatFIN, j.unknownTIN, "Example Holdings Ltd")
	runBrowserJourney(t, j.db, script)
}

func j53LookupScript(url, active, suspended, unknown, name string) string {
	return fmt.Sprintf(`
const url = %q;
const active = %q;
const suspended = %q;
const unknown = %q;
const name = %q;
function check(ok, message) { if (!ok) throw new Error(message) }
await page.open(url)
await page.eval(() => {
 const request = window.fetch
 window.fetch = async (...args) => {
  const response = await request(...args)
  window.reply = await response.clone().json()
  return response
 }
})
async function lookup(value, waitFor) {
 await page.eval(() => {
  const input = document.querySelector("input")
  input.focus()
  input.select()
 })
 await page.type(value)
 await page.press("Enter")
 await page.wait(waitFor)
}
check(await page.eval(() => document.documentElement.scrollWidth <= innerWidth), "horizontal overflow")
await lookup(active, "#result dd")
const activeReply = await page.eval(() => window.reply)
const activeText = await page.eval(() => document.querySelector("#result").innerText)
check(activeReply.valid === true && activeReply.status === "active" && Object.keys(activeReply).sort().join() === "status,valid", "active reply")
check(activeText.includes("Valid") && activeText.includes("Active") && !activeText.includes("Registered name"), "active page")
await lookup(suspended, "#result code")
const suspendedReply = await page.eval(() => window.reply)
const suspendedText = await page.eval(() => document.querySelector("#result").innerText)
const suspendedCode = await page.eval(() => document.querySelector("#result code").textContent)
check(suspendedReply.valid === false && suspendedReply.status === "suspended" && suspendedReply.name === name &&
 suspendedReply.effective_date && suspendedReply.answer_time && suspendedReply.consultation_reference, "suspended reply")
check(suspendedText.includes("Invalid") && suspendedText.includes("Suspended") && suspendedText.includes(name) &&
 suspendedText.includes("15 December 2026") && suspendedText.includes(suspendedReply.answer_time) &&
 suspendedCode === suspendedReply.consultation_reference, "suspended page")
await lookup(unknown, "#result dd")
const unknownReply = await page.eval(() => window.reply)
const unknownText = await page.eval(() => document.querySelector("#result").innerText)
const unknownCodes = await page.eval(() => document.querySelectorAll("#result code").length)
check(unknownReply.valid === false && unknownReply.status === "inactive" && !unknownReply.name && !unknownReply.consultation_reference, "unknown reply")
check(unknownText.includes("Invalid") && unknownText.includes("Inactive") && unknownCodes === 0 && !unknownText.includes(name), "unknown page")
console.log("journey passed")
`, url, active, suspended, unknown, name)
}
