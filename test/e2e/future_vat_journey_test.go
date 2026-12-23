package e2e

import (
	"net/http"
	"testing"
	"time"
)

const j26FutureVAT = "2027-01-01"

type j26TypeRegistration struct {
	Reference       string `json:"reference"`
	Taxpayer        string `json:"taxpayer"`
	Type            string `json:"type"`
	State           string `json:"state"`
	FIN             string `json:"fin"`
	RequestedStart  string `json:"requested_start"`
	EffectiveStart  string `json:"effective_start"`
	Frequency       string `json:"frequency"`
	FirstPeriodFrom string `json:"first_period_start"`
	Revision        int    `json:"revision"`
}

type j26Batch struct {
	Taxpayer      string                `json:"taxpayer"`
	TIN           string                `json:"tin"`
	Registrations []j26TypeRegistration `json:"registrations"`
}

type j26State struct {
	registrations   int64
	taxpayer        int64
	reg             string
	history         string
	activatedEvents int64
}

type j26Journey struct {
	t      *testing.T
	a      *app
	fx     approvedTaxpayer
	regRef string
}

func TestJ26FutureDatedVATActivationJourney(t *testing.T) {
	t.Parallel()
	j := &j26Journey{t: t, a: startApp(t, newTestDatabase(t, "j26").url)}
	j.fx = registerAndApproveTaxpayer(t, j.a, registrationSetup{})
	base := j.baseState()
	pending := j.pendingState()
	approved := j.approvedState()
	active := j.activeState()
	steps := []struct {
		name string
		act  func()
		want j26State
	}{
		{"a VAT start before today is refused naming the selection", j.refusePastStart, base},
		{"a VAT start beyond the ninety-day horizon is refused naming the selection", j.refuseHorizonStart, base},
		{"the owner requests VAT starting on a future date", j.requestFutureVAT, pending},
		{"the owner cannot approve the request they made", j.refuseOwnerApproval, pending},
		{"a checker approves VAT scheduled for the future start date", j.approveFutureVAT, approved},
		{"the daily run before the start date activates nothing", j.dailyBeforeStart, approved},
		{"the daily run on the start date activates VAT once", j.dailyOnStart, active},
		{"a repeated daily run on the start date activates nothing more", j.dailyRepeat, active},
		{"the owner reads the active VAT account and dated membership", j.readBackActiveVAT, active},
	}
	for _, step := range steps {
		t.Logf("%s", step.name)
		step.act()
		if got := j.snapshot(); got != step.want {
			t.Fatalf("%s: state = %+v, want %+v", step.name, got, step.want)
		}
	}
}

func (j *j26Journey) baseState() j26State {
	return j26State{
		taxpayer: journeyCount(j.t, j.a, `SELECT count(*) FROM taxpayer`),
	}
}

func (j *j26Journey) pendingState() j26State {
	state := j.baseState()
	state.registrations = 1
	state.reg = "pending::" + j26FutureVAT + ":nofin::"
	state.history = "type_registration_requested"
	return state
}

func (j *j26Journey) approvedState() j26State {
	state := j.pendingState()
	state.reg = "approved:" + j26FutureVAT + ":" + j26FutureVAT + ":fin::"
	state.history = "type_registration_requested,type_registration_approved"
	return state
}

func (j *j26Journey) activeState() j26State {
	state := j.approvedState()
	state.reg = "active:" + j26FutureVAT + ":" + j26FutureVAT + ":fin:monthly:" + j26FutureVAT
	state.history = "type_registration_requested,type_registration_approved,type_registration_activated"
	state.activatedEvents = 1
	return state
}

func (j *j26Journey) snapshot() j26State {
	t, a := j.t, j.a
	return j26State{
		registrations: journeyCount(t, a, `SELECT count(*) FROM type_registration`),
		taxpayer:      journeyCount(t, a, `SELECT count(*) FROM taxpayer`),
		reg: journeyScalar(t, a,
			`SELECT COALESCE((SELECT state || ':' || COALESCE(to_char(effective_start, 'YYYY-MM-DD'), '') || ':' ||
			        COALESCE(to_char(requested_start, 'YYYY-MM-DD'), '') || ':' ||
			        CASE WHEN COALESCE(fin, '') = '' THEN 'nofin' ELSE 'fin' END || ':' ||
			        COALESCE(frequency, '') || ':' || COALESCE(to_char(first_period_start, 'YYYY-MM-DD'), '')
			 FROM type_registration WHERE reference = $1), '')`, j.regRef),
		history: journeyScalar(t, a,
			`SELECT COALESCE((SELECT string_agg(action, ',' ORDER BY id) FROM history_record WHERE target = $1), '')`,
			j.regRef),
		activatedEvents: journeyCount(t, a,
			`SELECT count(*) FROM domain_events_outbox
			 WHERE subject = $1 AND event_type = 'io.civiclevy.registry.type_registration_activated'`,
			j.regRef),
	}
}

func (j *j26Journey) requestVAT(start string) httpResult {
	body := map[string]any{"selections": []any{
		map[string]any{"type": "vat", "voluntary": true, "requested_start": start},
	}}
	return journeyStepRequest(j.t, j.a, "request VAT", http.MethodPost,
		"/api/v1/taxpayers/"+j.fx.TIN+"/tax-types", testTokenApplicant1, body)
}

func (j *j26Journey) refusePastStart() {
	t := j.t
	resp := j.requestVAT("2026-12-14")
	journeyAssertIssue(t, "VAT start before today", resp,
		"/selections/0", "refused", "backdated_start")
}

func (j *j26Journey) refuseHorizonStart() {
	t := j.t
	resp := j.requestVAT("2027-06-01")
	journeyAssertIssue(t, "VAT start beyond horizon", resp,
		"/selections/0", "refused", "beyond_start_horizon")
}

func (j *j26Journey) requestFutureVAT() {
	t := j.t
	resp := j.requestVAT(j26FutureVAT)
	batch := journeyDecodeResponse[j26Batch](t, "request future VAT", resp, http.StatusOK)
	if batch.TIN != j.fx.TIN || len(batch.Registrations) != 1 {
		t.Fatalf("future VAT batch = %+v, want one request for %s", batch, j.fx.TIN)
	}
	reg := batch.Registrations[0]
	if reg.Reference == "" || reg.Type != "vat" || reg.State != "pending" ||
		reg.RequestedStart != j26FutureVAT || reg.EffectiveStart != "" || reg.FIN != "" ||
		reg.Taxpayer == "" || reg.Taxpayer != batch.Taxpayer {
		t.Fatalf("future VAT request = %+v, want pending VAT from %s", reg, j26FutureVAT)
	}
	j.regRef = reg.Reference
}

func (j *j26Journey) refuseOwnerApproval() {
	t := j.t
	resp := journeyStepRequest(t, j.a, "owner approves VAT", http.MethodPost,
		"/api/v1/taxpayers/"+j.fx.TIN+"/tax-types/"+j.regRef+"/approve",
		testTokenApplicant1, map[string]any{"revision": 1})
	journeyProblemResponse(t, "owner approves VAT", resp, http.StatusForbidden)
}

func (j *j26Journey) approveFutureVAT() {
	t := j.t
	resp := journeyStepRequest(t, j.a, "approve future VAT", http.MethodPost,
		"/api/v1/taxpayers/"+j.fx.TIN+"/tax-types/"+j.regRef+"/approve",
		testTokenCheckerA, map[string]any{"revision": 1})
	approved := journeyDecodeResponse[j26TypeRegistration](t, "approve future VAT", resp, http.StatusOK)
	if approved.Reference != j.regRef || approved.Type != "vat" || approved.State != "approved" ||
		approved.EffectiveStart != j26FutureVAT || approved.RequestedStart != j26FutureVAT ||
		approved.FIN == "" || approved.Revision != 1 {
		t.Fatalf("approved future VAT = %+v, want approved from %s with FIN", approved, j26FutureVAT)
	}
}

func (j *j26Journey) runDaily(day string) journeyDueWork {
	t := j.t
	j.a.clock.Set(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC))
	if day != j26FutureVAT {
		j.a.clock.Set(time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC))
	}
	resp := journeyStepRequest(t, j.a, "daily run", http.MethodPost, "/api/v1/due-work", testTokenService, map[string]any{})
	due := journeyDecodeResponse[journeyDueWork](t, "daily run", resp, http.StatusOK)
	if due.Date != day {
		t.Fatalf("daily run date = %q, want %s", due.Date, day)
	}
	return due
}

func (j *j26Journey) dailyBeforeStart() {
	t := j.t
	due := j.runDaily("2026-12-31")
	if due.ActivatedCount != 0 || due.BlockedCount != 0 || len(due.Order) != 0 {
		t.Fatalf("daily run before start = %+v, want nothing activated", due)
	}
	members := journeyDecodeResponse[[]j26TypeRegistration](t, "membership before start",
		journeyStepRequest(t, j.a, "membership before start", http.MethodGet,
			"/api/v1/taxpayers/"+j.fx.TIN+"/membership?date=2026-12-31", testTokenApplicant1, nil),
		http.StatusOK)
	if len(members) != 0 {
		t.Fatalf("membership before start = %+v, want empty", members)
	}
}

func (j *j26Journey) dailyOnStart() {
	t := j.t
	due := j.runDaily(j26FutureVAT)
	if due.ActivatedCount != 1 || len(due.Order) != 1 ||
		due.Order[0].Stage != "activate_due_types" || due.Order[0].Kind != "type_activation" ||
		due.Order[0].Target != j.regRef || due.Order[0].Reference != j.regRef {
		t.Fatalf("daily run on start = %+v, want VAT %s activated once", due, j.regRef)
	}
}

func (j *j26Journey) dailyRepeat() {
	t := j.t
	due := j.runDaily(j26FutureVAT)
	if due.ActivatedCount != 0 || len(due.Order) != 0 {
		t.Fatalf("repeated daily run = %+v, want no work", due)
	}
}

func (j *j26Journey) readBackActiveVAT() {
	t := j.t
	resp := journeyStepRequest(t, j.a, "read tax types", http.MethodGet,
		"/api/v1/taxpayers/"+j.fx.TIN+"/tax-types", testTokenApplicant1, nil)
	registrations := journeyDecodeResponse[[]j26TypeRegistration](t, "read tax types", resp, http.StatusOK)
	if len(registrations) != 1 {
		t.Fatalf("tax types = %+v, want one VAT registration", registrations)
	}
	reg := registrations[0]
	if reg.Reference != j.regRef || reg.Type != "vat" || reg.State != "active" ||
		reg.EffectiveStart != j26FutureVAT || reg.RequestedStart != j26FutureVAT ||
		reg.FIN == "" || reg.Frequency != "monthly" || reg.FirstPeriodFrom != j26FutureVAT {
		t.Fatalf("active VAT account = %+v", reg)
	}
	members := journeyDecodeResponse[[]j26TypeRegistration](t, "membership on start",
		journeyStepRequest(t, j.a, "membership on start", http.MethodGet,
			"/api/v1/taxpayers/"+j.fx.TIN+"/membership?date="+j26FutureVAT, testTokenApplicant1, nil),
		http.StatusOK)
	if len(members) != 1 || members[0].Reference != j.regRef || members[0].Type != "vat" ||
		members[0].State != "active" || members[0].EffectiveStart != j26FutureVAT {
		t.Fatalf("membership on start = %+v, want active VAT from %s", members, j26FutureVAT)
	}
}
