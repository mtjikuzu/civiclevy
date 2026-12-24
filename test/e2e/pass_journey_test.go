package e2e

import (
	"net/http"
	"testing"
	"time"
)

const (
	j09PassToday = "2026-12-15"
	j09PassEnd   = "2027-01-14"
	j09PassA     = "TEMP00000001"
)

type j13PassView struct {
	Reference   string           `json:"reference"`
	State       string           `json:"state"`
	Revision    int              `json:"revision"`
	Purpose     string           `json:"purpose"`
	Holds       []string         `json:"holds"`
	Owner       string           `json:"owner"`
	Party       string           `json:"party"`
	PassReason  string           `json:"pass_reason"`
	TaxpayerRef string           `json:"taxpayer_reference"`
	Taxpayer    *taxpayerSummary `json:"taxpayer"`
	Pass        *tradingPass     `json:"pass"`
}

type j09State struct {
	parties           int64
	applications      int64
	taxpayers         int64
	typeRegistrations int64
	conversionApp     string
	conversionTypes   string
	partyRevision     int64
	pass              string
	passHistory       string
}

type j09Journey struct {
	t        *testing.T
	a        *app
	ref      string
	convert  string
	party    string
	taxpayer string
}

func newJ09Journey(t *testing.T, label string) *j09Journey {
	t.Helper()
	return &j09Journey{t: t, a: startApp(t, newTestDatabase(t, label).url)}
}

func TestJ09PassExpiryJourney(t *testing.T) {
	t.Parallel()
	j := newJ09Journey(t, "j09-expiry")
	issued := j.issuedState()
	expired := issued
	expired.pass = "TEMP00000001:expired:2:" + j09PassToday + ":" + j09PassEnd + ":none"
	expired.passHistory = "pass_issued,pass_expired"
	steps := []struct {
		name string
		act  func()
		want j09State
	}{
		{"a light entry is submitted without domestic financial fields", j.submitPass, j.submittedState()},
		{"an independent checker approves the pass for thirty days", j.approvePass, issued},
		{"the clock reaches day thirty before the daily run", j.advanceToExpiryDay, issued},
		{"an expired pass cannot be presented before the daily run", j.refuseExpiredPassUse(1), issued},
		{"the daily run expires the pass once", j.runDailyExpiry, expired},
		{"a repeated daily run expires nothing more", j.repeatDailyExpiry, expired},
		{"the expired pass cannot be presented after the daily run", j.refuseExpiredPassUse(2), expired},
	}
	for _, step := range steps {
		t.Logf("%s", step.name)
		step.act()
		if got := j.snapshot(); got != step.want {
			t.Fatalf("%s: state = %+v, want %+v", step.name, got, step.want)
		}
	}
}

func TestJ09PassConversionJourney(t *testing.T) {
	t.Parallel()
	j := newJ09Journey(t, "j09-convert")
	issued := j.issuedState()
	submitted := j.submittedConversionState()
	converted := j.convertedState()
	steps := []struct {
		name string
		act  func()
		want j09State
	}{
		{"a light entry is submitted and approved as a live pass", j.preparePass, issued},
		{"the clock reaches day thirty before the daily run", j.advanceToExpiryDay, issued},
		{"another applicant and a maker cannot convert the pass", j.refuseForeignConversion, issued},
		{"a conversion without a revision is refused naming the field", j.refuseMissingRevision, issued},
		{"a conversion changing the identity document is refused naming the field", j.refuseIdentityChange, issued},
		{"the holder converts the expiring pass into a full registration application", j.submitConversion, submitted},
		{"the owner cannot approve their own conversion", j.refuseOwnerApproval, submitted},
		{"an independent checker approves the conversion and retires the pass", j.approveConversion, converted},
		{"the daily run does not expire the converted pass", j.runDailyWithoutExpiry, converted},
		{"the converted pass cannot be converted again", j.refuseConvertedPassAgain, converted},
	}
	for _, step := range steps {
		t.Logf("%s", step.name)
		step.act()
		if got := j.snapshot(); got != step.want {
			t.Fatalf("%s: state = %+v, want %+v", step.name, got, step.want)
		}
	}
}

func (j *j09Journey) submittedState() j09State {
	return j09State{applications: 1}
}

func (j *j09Journey) issuedState() j09State {
	return j09State{
		parties: 1, applications: 1,
		partyRevision: 1,
		pass:          "TEMP00000001:live:1:" + j09PassToday + ":" + j09PassEnd + ":none",
		passHistory:   "pass_issued",
	}
}

func (j *j09Journey) submittedConversionState() j09State {
	state := j.issuedState()
	state.applications = 2
	state.conversionApp = "submitted:1:conversion"
	return state
}

func (j *j09Journey) convertedState() j09State {
	state := j.submittedConversionState()
	state.taxpayers = 1
	state.conversionApp = "completed:1:conversion"
	state.conversionTypes = "customs_excise=pending:,income_tax=pending:"
	state.partyRevision = 2
	state.typeRegistrations = 2
	state.pass = "TEMP00000001:converted:2:" + j09PassToday + ":" + j09PassEnd + ":linked"
	state.passHistory = "pass_issued,pass_converted"
	return state
}

func (j *j09Journey) snapshot() j09State {
	t, a := j.t, j.a
	return j09State{
		parties:           journeyCount(t, a, `SELECT count(*) FROM party`),
		applications:      journeyCount(t, a, `SELECT count(*) FROM party_application`),
		taxpayers:         journeyCount(t, a, `SELECT count(*) FROM taxpayer`),
		typeRegistrations: journeyCount(t, a, `SELECT count(*) FROM type_registration`),
		conversionApp: journeyScalar(t, a,
			`SELECT COALESCE((SELECT state || ':' || revision || ':' || purpose FROM party_application WHERE reference = $1), '')`,
			j.convert),
		conversionTypes: journeyScalar(t, a,
			`SELECT COALESCE(string_agg(type || '=' || state || ':' || COALESCE(to_char(effective_start, 'YYYY-MM-DD'), ''), ',' ORDER BY type), '')
			 FROM type_registration WHERE source_application = $1`, j.convert),
		partyRevision: journeyCount(t, a,
			`SELECT COALESCE((SELECT revision FROM party WHERE reference = $1), 0)`, j.party),
		pass:        j.passRow(),
		passHistory: journeyScalar(t, a, `SELECT COALESCE((SELECT string_agg(action, ',' ORDER BY id) FROM history_record WHERE target = $1), '')`, j09PassA),
	}
}

func (j *j09Journey) passRow() string {
	return journeyScalar(j.t, j.a,
		`SELECT COALESCE((SELECT identifier || ':' || state || ':' || revision || ':' ||
		        to_char(starts, 'YYYY-MM-DD') || ':' || to_char(ends, 'YYYY-MM-DD') || ':' ||
		        CASE WHEN successor IS NULL OR successor = '' THEN 'none' ELSE 'linked' END
		 FROM trading_pass WHERE identifier = $1), '')`, j09PassA)
}

func (j *j09Journey) lightProfile() map[string]any {
	profile := validIndividualProfile()
	for _, field := range []string{"annual_turnover", "employee_count", "expected_refund", "bank_reference"} {
		delete(profile, field)
	}
	return profile
}

func (j *j09Journey) submitPass() {
	t := j.t
	body := map[string]any{"kind": "individual", "profile": j.lightProfile(), "pass_reason": "occasional_trade"}
	resp := journeyStepRequest(t, j.a, "submit light entry", http.MethodPost, "/api/v1/registrations/light", testTokenApplicant1, body)
	pending := journeyDecodeResponse[j13PassView](t, "submit light entry", resp, http.StatusOK)
	if pending.Reference == "" || pending.State != "submitted" || pending.Pass != nil ||
		pending.PassReason != "occasional_trade" {
		t.Fatalf("pending light application = %+v, want submitted without a pass", pending)
	}
	j.ref = pending.Reference
}

func (j *j09Journey) approvePass() {
	t := j.t
	resp := journeyStepRequest(t, j.a, "approve light entry", http.MethodPost,
		"/api/v1/registrations/"+j.ref+"/approve", testTokenCheckerA, map[string]any{"revision": 1})
	issued := journeyDecodeResponse[j13PassView](t, "approve light entry", resp, http.StatusOK)
	pass := issued.Pass
	if issued.Reference != j.ref || issued.State != "completed" || pass == nil ||
		pass.Identifier != j09PassA || pass.State != "live" || pass.Starts != j09PassToday ||
		pass.Ends != j09PassEnd || pass.Revision != 1 || pass.Reason != "occasional_trade" ||
		issued.Taxpayer != nil || issued.TaxpayerRef != "" {
		t.Fatalf("issued pass = %+v application=%+v, want live pass %s without taxpayer", pass, issued, j09PassA)
	}
	j.party = issued.Party
}

func (j *j09Journey) preparePass() {
	j.t.Helper()
	j.submitPass()
	j.approvePass()
}

func (j *j09Journey) advanceToExpiryDay() {
	j.t.Helper()
	j.a.clock.Set(time.Date(2027, 1, 14, 0, 0, 0, 0, time.UTC))
}

func (j *j09Journey) refuseExpiredPassUse(revision int) func() {
	return func() {
		j.t.Helper()
		resp := journeyStepRequest(j.t, j.a, "present expired pass", http.MethodPost,
			"/api/v1/registrations/"+j.ref+"/pass/use", testTokenApplicant1,
			map[string]any{"revision": revision, "reason": "presentation at the expiry boundary"})
		journeyConflict(j.t, "present expired pass", resp, "/pass", "pass_state_refused")
	}
}

func (j *j09Journey) runDailyExpiry() {
	t := j.t
	resp := journeyStepRequest(t, j.a, "daily pass expiry", http.MethodPost, "/api/v1/due-work", testTokenService, map[string]any{})
	due := journeyDecodeResponse[journeyDueWork](t, "daily pass expiry", resp, http.StatusOK)
	if due.Date != j09PassEnd || due.ExpiredPassCount != 1 || len(due.Order) != 1 ||
		due.Order[0].Stage != "expire_passes" || due.Order[0].Kind != "pass_expired" ||
		due.Order[0].Target != j09PassA {
		t.Fatalf("daily pass expiry = %+v, want only pass %s expired", due, j09PassA)
	}
}

func (j *j09Journey) repeatDailyExpiry() {
	j.t.Helper()
	j.assertDailyWithoutExpiry("repeated daily pass expiry")
}

func (j *j09Journey) runDailyWithoutExpiry() {
	j.t.Helper()
	j.assertDailyWithoutExpiry("daily run after conversion")
}

func (j *j09Journey) assertDailyWithoutExpiry(label string) {
	t := j.t
	resp := journeyStepRequest(t, j.a, label, http.MethodPost, "/api/v1/due-work", testTokenService, map[string]any{})
	due := journeyDecodeResponse[journeyDueWork](t, label, resp, http.StatusOK)
	if due.ExpiredPassCount != 0 || len(due.Order) != 0 {
		t.Fatalf("%s = %+v, want no work", label, due)
	}
}

func (j *j09Journey) conversionBody(revision *int, profile map[string]any) map[string]any {
	body := map[string]any{
		"kind":    "individual",
		"profile": profile,
		"selections": []any{
			map[string]any{"type": "customs_excise", "requested_start": "on_completion"},
			map[string]any{"type": "income_tax", "requested_start": "on_completion"},
		},
	}
	if revision != nil {
		body["revision"] = *revision
	}
	return body
}

func (j *j09Journey) refuseForeignConversion() {
	t := j.t
	path := "/api/v1/registrations/" + j.ref + "/pass/convert"
	revision := 1
	body := j.conversionBody(&revision, validIndividualProfile())
	other := journeyStepRequest(t, j.a, "other applicant conversion", http.MethodPost, path, testTokenApplicant2, body)
	journeyProblemResponse(t, "other applicant conversion", other, http.StatusNotFound)
	maker := journeyStepRequest(t, j.a, "maker conversion", http.MethodPost, path, testTokenMakerA, body)
	journeyProblemResponse(t, "maker conversion", maker, http.StatusForbidden)
}

func (j *j09Journey) refuseMissingRevision() {
	t := j.t
	resp := journeyStepRequest(t, j.a, "conversion without revision", http.MethodPost,
		"/api/v1/registrations/"+j.ref+"/pass/convert", testTokenApplicant1,
		j.conversionBody(nil, validIndividualProfile()))
	journeyAssertIssue(t, "conversion without revision", resp,
		"/revision", "missing", "revision is required")
}

func (j *j09Journey) refuseIdentityChange() {
	t := j.t
	profile := validIndividualProfile()
	profile["identity"] = map[string]any{
		"document_kind":   "card",
		"issuing_country": "HOME",
		"document_number": "000000009",
	}
	revision := 1
	resp := journeyStepRequest(t, j.a, "conversion with another identity", http.MethodPost,
		"/api/v1/registrations/"+j.ref+"/pass/convert", testTokenApplicant1, j.conversionBody(&revision, profile))
	journeyAssertIssue(t, "conversion with another identity", resp,
		"/profile/identity", "not_allowed", "cannot be changed")
}

func (j *j09Journey) submitConversion() {
	t := j.t
	revision := 1
	resp := journeyStepRequest(t, j.a, "convert pass", http.MethodPost,
		"/api/v1/registrations/"+j.ref+"/pass/convert", testTokenApplicant1,
		j.conversionBody(&revision, validIndividualProfile()))
	pending := journeyDecodeResponse[j13PassView](t, "convert pass", resp, http.StatusOK)
	if pending.Reference == "" || pending.Reference == j.ref || pending.State != "submitted" ||
		pending.Revision != 1 || pending.Purpose != "conversion" || pending.Party != j.party ||
		pending.Taxpayer != nil {
		t.Fatalf("conversion submission = %+v, want submitted conversion for party %s", pending, j.party)
	}
	j.convert = pending.Reference
}

func (j *j09Journey) refuseOwnerApproval() {
	t := j.t
	resp := journeyStepRequest(t, j.a, "owner approves conversion", http.MethodPost,
		"/api/v1/registrations/"+j.convert+"/approve", testTokenApplicant1, map[string]any{"revision": 1})
	journeyProblemResponse(t, "owner approves conversion", resp, http.StatusForbidden)
}

func (j *j09Journey) approveConversion() {
	t := j.t
	resp := journeyStepRequest(t, j.a, "approve conversion", http.MethodPost,
		"/api/v1/registrations/"+j.convert+"/approve", testTokenCheckerA, map[string]any{"revision": 1})
	done := journeyDecodeResponse[j13PassView](t, "approve conversion", resp, http.StatusOK)
	if done.State != "completed" || done.Party != j.party || done.Taxpayer == nil ||
		done.Taxpayer.Party != j.party || done.Taxpayer.Status != "active" || done.Taxpayer.TIN == "" {
		t.Fatalf("completed conversion = %+v, want one active taxpayer for the pass party", done)
	}
	j.taxpayer = done.Taxpayer.Reference
	if got := journeyScalar(t, j.a, `SELECT COALESCE(successor, '') FROM trading_pass WHERE identifier = $1`, j09PassA); got != j.taxpayer {
		t.Fatalf("pass successor = %q, want taxpayer %s", got, j.taxpayer)
	}
	if got := journeyCount(t, j.a,
		`SELECT count(*) FROM type_registration WHERE source_application = $1 AND state = 'pending' AND effective_start IS NULL`,
		j.convert); got != 2 {
		t.Fatalf("pending converted type registrations = %d, want 2", got)
	}
}

func (j *j09Journey) refuseConvertedPassAgain() {
	t := j.t
	revision := 2
	resp := journeyStepRequest(t, j.a, "convert retired pass", http.MethodPost,
		"/api/v1/registrations/"+j.ref+"/pass/convert", testTokenApplicant1,
		j.conversionBody(&revision, validIndividualProfile()))
	journeyConflict(t, "convert retired pass", resp, "/pass", "pass_state_refused")
}
