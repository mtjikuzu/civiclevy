package registration

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

var (
	e3bFinalChecker = auth.Principal{
		ID:      domain.PrincipalID("principal-e3b-final-checker"),
		Roles:   []auth.Role{auth.RoleChecker},
		Office:  auth.Office("A"),
		Offices: []auth.Office{"A"},
	}
	e3bOtherChecker = auth.Principal{
		ID:      domain.PrincipalID("principal-e3b-other-checker"),
		Roles:   []auth.Role{auth.RoleChecker},
		Office:  auth.Office("A"),
		Offices: []auth.Office{"A"},
	}
	e3bMaker = auth.Principal{
		ID:      domain.PrincipalID("principal-e3b-maker"),
		Roles:   []auth.Role{auth.RoleMaker},
		Office:  auth.Office("A"),
		Offices: []auth.Office{"A"},
	}
)

type e3bFixture struct {
	s      *testServer
	app    Application
	active map[string]TypeRegistration
	vat    TypeRegistration
	open   *LocalOpenCasesAdapter
	filing SuspensionFilingFixture
}

func e3bStringPtr(value string) *string { return &value }
func e3bIntPtr(value int) *int          { return &value }

func newE3bFixture(t *testing.T, number, given, family string, types ...string) *e3bFixture {
	t.Helper()
	if len(types) == 0 {
		types = []string{"vat"}
	}
	open := NewLocalOpenCasesAdapter()
	filing := newSuspensionFilingAdapter()
	s := newTestServerWith(t,
		WithOpenCasesPort(open), WithSuspensionFilingPort(filing))
	app := approveBusiness(t, s, number, given, family, "500000.00", []any{})
	today := fixedInstant.Format("2006-01-02")
	active := activateTypes(t, s, app.Taxpayer.TIN, today, types...)
	vat, ok := active["vat"]
	if !ok {
		vat = active[types[0]]
	}
	seedZeroBalances(t, s, activeReferences(active)...)
	return &e3bFixture{
		s: s, app: app, active: active, vat: vat,
		open: open, filing: filing,
	}
}

// e3bFinalToken is the checker who records gates and takes the final
// decision. The supervisor who opens a case approves its status request as
// tokenCheckerA, so this checker is independent of both maker and supervisor.
const e3bFinalToken = tokenCheckerFields

// e3bSupervisorID is the principal tokenCheckerA resolves to.
const e3bSupervisorID = "principal-checker-a"

func e3bCasePath(reference, action string) string {
	path := "/api/v1/suspension-cases/" + reference
	if action != "" {
		path += "/" + action
	}
	return path
}

func e3bToday(fx *e3bFixture) string {
	return suspensionToday(fx.s.svc.clock.Now())
}

func e3bRevision(t *testing.T, fx *e3bFixture, registration string) int {
	t.Helper()
	return int(scalarInt(t, fx.s.store, `SELECT revision FROM type_registration WHERE reference = $1`, registration))
}

// e3bProposeSuspension posts a maker's suspension proposal through the status
// route, starting today unless extra names another event_date.
func e3bProposeSuspension(t *testing.T, fx *e3bFixture, reg TypeRegistration, reason string,
	extra map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body := map[string]any{"event_date": e3bToday(fx)}
	for key, value := range extra {
		body[key] = value
	}
	return fx.s.request(t, tokenMakerA, http.MethodPost, typeStatusRequestsPath(fx.app.Taxpayer.TIN, reg.Reference),
		proposeStatusBody(t, e3bRevision(t, fx, reg.Reference), TypeStatusProposalSuspended, reason, body), "")
}

// e3bOpenCaseFor opens a pending case the way the running service does: a
// maker proposes the suspension and the supervisor's approval of that status
// request opens exactly one case bound to the registration.
func e3bOpenCaseFor(t *testing.T, fx *e3bFixture, reg TypeRegistration, reason string,
	extra map[string]any) SuspensionCase {
	t.Helper()
	proposal := e3bProposeSuspension(t, fx, reg, reason, extra)
	assertStatus(t, proposal, http.StatusOK)
	return e3bApproveProposal(t, fx, reg, decodeTypeStatusRequest(t, proposal))
}

// e3bApproveProposal is the supervisor's approval of a suspension proposal,
// which opens its pending case.
func e3bApproveProposal(t *testing.T, fx *e3bFixture, reg TypeRegistration, statusReq TypeStatusRequest) SuspensionCase {
	t.Helper()
	approval := fx.s.request(t, tokenCheckerA, http.MethodPost,
		typeStatusDecisionPath(fx.app.Taxpayer.TIN, reg.Reference, statusReq.Reference, "approve"),
		actionBody(t, statusReq.TargetRevision, "supervisor approval"), "")
	assertStatus(t, approval, http.StatusOK)
	c := e3bStoredCase(t, fx, requireSuspensionCaseReference(t, decodeTypeRegistration(t, approval)))
	requireEqual(t, "opened case state", c.State, SuspensionCaseStateOpened)
	requireEqual(t, "opened case revision", c.Revision, 1)
	requireEqual(t, "opened case supervisor", c.Supervisor, e3bSupervisorID)
	return c
}

func e3bOpenCase(t *testing.T, fx *e3bFixture, reason string) SuspensionCase {
	t.Helper()
	return e3bOpenCaseFor(t, fx, fx.vat, reason, nil)
}

// e3bStoredCase reads one case with its checks and review records.
func e3bStoredCase(t *testing.T, fx *e3bFixture, reference string) SuspensionCase {
	t.Helper()
	c, found, err := loadSuspensionCase(t.Context(), fx.s.store, reference, false)
	if err != nil || !found {
		t.Fatalf("load suspension case %s: found=%v err=%v", reference, found, err)
	}
	if c.Checks, err = loadSuspensionChecks(t.Context(), fx.s.store, reference); err != nil {
		t.Fatalf("load suspension checks: %v", err)
	}
	if err := hydrateSuspensionReview(t.Context(), fx.s.store, &c); err != nil {
		t.Fatalf("load suspension review: %v", err)
	}
	return c
}

// e3bRecordGates records all three gates as passed through the gate routes.
// The balances gate re-reads the Accounting snapshot, so it records what the
// evidence shows rather than the requested outcome.
func e3bRecordGates(t *testing.T, fx *e3bFixture, reference string) SuspensionCase {
	t.Helper()
	var c SuspensionCase
	for _, kind := range suspensionGateKinds {
		rec := fx.s.request(t, e3bFinalToken, http.MethodPost, e3bCasePath(reference, "checks/"+kind),
			`{"outcome":"passed"}`, "")
		assertStatus(t, rec, http.StatusOK)
		c = decodeSuspensionCaseForTest(t, rec)
	}
	return c
}

// e3bEvaluate clears a case through the gate routes.
func e3bEvaluate(t *testing.T, fx *e3bFixture, reference string) SuspensionCase {
	t.Helper()
	return e3bRecordGates(t, fx, reference)
}

// e3bRunDailyCheck runs the scheduled daily work, which queries the Audit,
// Enforcement and Filing adapters for every pending case, and returns the case.
func e3bRunDailyCheck(t *testing.T, fx *e3bFixture, reference, requestID string) SuspensionCase {
	t.Helper()
	e3gRunDaily(t, fx, requestID)
	return e3bStoredCase(t, fx, reference)
}

func e3bDecide(t *testing.T, fx *e3bFixture, token, reference, action, body string) *httptest.ResponseRecorder {
	t.Helper()
	return fx.s.request(t, token, http.MethodPost, e3bCasePath(reference, action), body, "")
}

func e3bFindCheck(t *testing.T, checks []SuspensionCheck, kind string) SuspensionCheck {
	t.Helper()
	for _, check := range checks {
		if check.Kind == kind {
			return check
		}
	}
	t.Fatalf("check %q missing from %+v", kind, checks)
	return SuspensionCheck{}
}

func e3bOutboxCount(t *testing.T, fx *e3bFixture, eventType string) int64 {
	t.Helper()
	return scalarInt(t, fx.s.store,
		`SELECT count(*) FROM domain_events_outbox WHERE event_type = $1`,
		outbox.EventType(eventType))
}

func e3bTaskCount(t *testing.T, fx *e3bFixture, destination string) int64 {
	t.Helper()
	return scalarInt(t, fx.s.store,
		`SELECT count(*) FROM task_notice WHERE destination = $1`, destination)
}

func e3bRegistrationState(t *testing.T, fx *e3bFixture, reference string) string {
	t.Helper()
	return scalarString(t, fx.s.store, `SELECT state FROM type_registration WHERE reference = $1`, reference)
}

func e3bCaseState(t *testing.T, fx *e3bFixture, reference string) string {
	t.Helper()
	return scalarString(t, fx.s.store, `SELECT state FROM suspension_case WHERE reference = $1`, reference)
}

func TestE3bUnpostedBoundary(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		evaluated  time.Time
		unpostedAt time.Time
		escalates  bool
	}{
		{
			name:       "exactly 2 business days",
			evaluated:  time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC),
			unpostedAt: time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC),
			escalates:  false,
		},
		{
			name:       "2 calendar days over weekend within 2 business days",
			evaluated:  time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC),
			unpostedAt: time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC),
			escalates:  false,
		},
		{
			name:       "beyond 2 business days",
			evaluated:  time.Date(2026, 12, 15, 12, 0, 1, 0, time.UTC),
			unpostedAt: time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC),
			escalates:  true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fx := newE3bFixture(t, "000000602", "Olga", "Oak")
			clk := useMutableClock(t, fx.s)
			clk.Set(tc.evaluated)
			fx.filing.SeedUnpostedReturn(fx.app.TaxpayerRef, "vat", UnpostedReturn{
				Obligation: "vat-2026-11", TaxType: "vat", UnpostedAt: tc.unpostedAt,
			})
			c := e3bOpenCase(t, fx, "boundary check")
			evaluated := e3bRunDailyCheck(t, fx, c.Reference, "req-e3b-boundary")
			check := e3bFindCheck(t, evaluated.Checks, SuspensionCheckUnpostedReturns)
			wantOutcome := SuspensionCheckFailed
			wantNotices := int64(0)
			if tc.escalates {
				wantOutcome = SuspensionCheckEscalated
				wantNotices = 1
			}
			if check.Outcome != wantOutcome {
				t.Fatalf("outcome = %q, want %q", check.Outcome, wantOutcome)
			}
			if got := e3bOutboxCount(t, fx, outbox.ActionSuspensionReturnEscalated); got != wantNotices {
				t.Fatalf("escalation notices = %d, want %d", got, wantNotices)
			}
		})
	}
}

func TestE3bDebitDay29NoEnforcement(t *testing.T) {
	t.Parallel()
	fx29 := newE3bFixture(t, "000000604", "Quinn", "Quest")
	notice29 := fixedInstant.AddDate(0, 0, -29).Format("2006-01-02")
	seedBalance(t, fx29.s, fx29.vat.Reference, unpaidDebit("100.00", notice29))
	c29 := e3bOpenCase(t, fx29, "debit before day 30")
	evaluated29 := e3bEvaluate(t, fx29, c29.Reference)
	if evaluated29.State != SuspensionCaseStateCleared {
		t.Fatalf("29-day case state = %q, want cleared", evaluated29.State)
	}
	if got := e3bTaskCount(t, fx29, SuspensionTaskDestinationEnforcement); got != 0 {
		t.Fatalf("29-day enforcement tasks = %d, want 0", got)
	}
	if got := e3bTaskCount(t, fx29, SuspensionTaskDestinationCollection); got != 1 {
		t.Fatalf("29-day collection tasks = %d, want 1", got)
	}
}

// TestE3bAcceptanceThroughRoutes drives the three E3b acceptance cases
// through the entry points the running service uses: the status proposal and
// supervisor approval routes open the case, the daily run or the gate routes
// evaluate it against the local Audit, Filing and Accounting adapters, and the
// final decision route performs the suspension. Each evaluation runs twice, so
// the expected task and notice counts also prove the writes are idempotent.
func TestE3bAcceptanceThroughRoutes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, number, given, family string
		types                       []string
		setup                       func(*testing.T, *e3bFixture)
		evaluate                    func(*testing.T, *e3bFixture, string) SuspensionCase
		caseState, gate, outcome    string
		tasks                       map[string]int64
		notices                     map[string]int64
		decision                    int
		suspended                   bool
	}{
		{
			name: "unposted return beyond two business days escalates and blocks", number: "000000601",
			given: "Nora", family: "North", types: []string{"vat"},
			setup: func(t *testing.T, fx *e3bFixture) {
				t.Helper()
				fx.filing.SeedUnpostedReturn(fx.app.TaxpayerRef, "vat", UnpostedReturn{
					Obligation: "vat-2026-11", TaxType: "vat", UnpostedAt: fixedInstant.AddDate(0, 0, -5),
				})
			},
			evaluate: func(t *testing.T, fx *e3bFixture, ref string) SuspensionCase {
				t.Helper()
				e3bRunDailyCheck(t, fx, ref, "req-e3b-acceptance-daily-1")
				return e3bRunDailyCheck(t, fx, ref, "req-e3b-acceptance-daily-2")
			},
			caseState: SuspensionCaseStateBlocked, gate: SuspensionCheckUnpostedReturns, outcome: SuspensionCheckEscalated,
			tasks:    map[string]int64{SuspensionTaskDestinationManager: 1, SuspensionTaskDestinationReturnOfficer: 1},
			notices:  map[string]int64{outbox.ActionSuspensionReturnEscalated: 1},
			decision: http.StatusConflict,
		},
		{
			name: "unpaid debit on day 30 tasks enforcement and blocks", number: "000000603",
			given: "Pia", family: "Pine", types: []string{"vat"},
			setup: func(t *testing.T, fx *e3bFixture) {
				t.Helper()
				seedBalance(t, fx.s, fx.vat.Reference, unpaidDebit("100.00", fixedInstant.AddDate(0, 0, -30).Format(isoDateLayout)))
			},
			evaluate: func(t *testing.T, fx *e3bFixture, ref string) SuspensionCase {
				t.Helper()
				e3bRecordGates(t, fx, ref)
				return e3bRecordGates(t, fx, ref)
			},
			caseState: SuspensionCaseStateBlocked, gate: SuspensionCheckBalances, outcome: SuspensionCheckEscalated,
			tasks:    map[string]int64{SuspensionTaskDestinationEnforcement: 1, SuspensionTaskDestinationCollection: 1},
			notices:  map[string]int64{outbox.ActionSuspensionPaymentNotice: 1},
			decision: http.StatusConflict,
		},
		{
			name: "all three gates clear and an independent checker suspends only the target", number: "000000605",
			given: "Rami", family: "River", types: []string{"vat", "income_tax"},
			setup: func(t *testing.T, fx *e3bFixture) {
				t.Helper()
				seedBalance(t, fx.s, fx.vat.Reference, creditBalance("40.00"))
			},
			evaluate: func(t *testing.T, fx *e3bFixture, ref string) SuspensionCase {
				t.Helper()
				e3bRecordGates(t, fx, ref)
				return e3bRecordGates(t, fx, ref)
			},
			caseState: SuspensionCaseStateCleared, gate: SuspensionCheckBalances, outcome: SuspensionCheckPassed,
			tasks:    map[string]int64{SuspensionTaskDestinationAccounting: 1},
			notices:  map[string]int64{outbox.ActionSuspensionExecuted: 1},
			decision: http.StatusOK, suspended: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fx := newE3bFixture(t, tc.number, tc.given, tc.family, tc.types...)
			tc.setup(t, fx)
			c := e3bOpenCase(t, fx, "seasonal suspension")
			evaluated := tc.evaluate(t, fx, c.Reference)
			requireEqual(t, "case state after evaluation", evaluated.State, tc.caseState)
			check := e3bFindCheck(t, evaluated.Checks, tc.gate)
			requireEqual(t, tc.gate+" outcome", check.Outcome, tc.outcome)
			requireTrue(t, "gate evaluation time recorded", check.EvaluatedAt != nil)
			for destination, want := range tc.tasks {
				requireEqual(t, destination+" tasks", e3bTaskCount(t, fx, destination), want)
			}

			decision := e3bDecide(t, fx, e3bFinalToken, c.Reference, "approve", e3fReasonBody(t, "clearance verified"))
			assertStatus(t, decision, tc.decision)
			for action, want := range tc.notices {
				requireEqual(t, action+" notices", e3bOutboxCount(t, fx, action), want)
			}
			e3bAssertDecisionOutcome(t, fx, c, tc.suspended)
		})
	}
}

// e3bAssertDecisionOutcome checks the durable result of the final decision:
// only the target registration changes, with one history row, one owner
// notice and one Filing pause when it is suspended and none otherwise.
func e3bAssertDecisionOutcome(t *testing.T, fx *e3bFixture, c SuspensionCase, suspended bool) {
	t.Helper()
	wantState, wantCount := TypeRegistrationStateActive, int64(0)
	if suspended {
		wantState, wantCount = TypeRegistrationStateSuspended, 1
		stored := e3bStoredCase(t, fx, c.Reference)
		requireEqual(t, "executed case state", stored.State, SuspensionCaseStateExecuted)
		requireEqual(t, "final checker", stored.FinalChecker, "principal-checker-fields")
	}
	requireEqual(t, "target state", e3bRegistrationState(t, fx, fx.vat.Reference), wantState)
	requireEqual(t, "suspension history rows", scalarInt(t, fx.s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
		fx.vat.Reference, ActionTypeRegistrationSuspended), wantCount)
	requireEqual(t, "owner execution notices", scalarInt(t, fx.s.store,
		`SELECT count(*) FROM domain_events_outbox
		 WHERE event_type = $1 AND data->>'recipient' = 'principal-owner' AND data->>'registration_reference' = $2`,
		outbox.EventType(outbox.ActionSuspensionExecuted), fx.vat.Reference), wantCount)
	pauses := e3bPausesForRegistration(fx.filing.PauseInstructions(), fx.vat.Reference)
	requireEqual(t, "filing pause instructions", int64(len(pauses)), wantCount)
	requireStoredFilingInstructionCount(t, fx.filing, fx.s.store, "pause", c.Reference,
		fx.app.TaxpayerRef, fx.vat.Reference, wantCount)
	if suspended {
		if pauses[0].CaseReference != c.Reference || pauses[0].Registration != fx.vat.Reference ||
			pauses[0].TaxType != "vat" || pauses[0].Instruction != "pause" {
			t.Fatalf("filing pause instruction = %+v, want pause for case %s", pauses[0], c.Reference)
		}
	}
	requireEqual(t, "refund payout rows", scalarInt(t, fx.s.store, `SELECT count(*) FROM refund_payout`), int64(0))
	for code, sibling := range fx.active {
		if sibling.Reference == fx.vat.Reference {
			continue
		}
		requireEqual(t, code+" sibling state", e3bRegistrationState(t, fx, sibling.Reference), TypeRegistrationStateActive)
		requireEqual(t, code+" sibling filing instructions",
			int64(len(e3bPausesForRegistration(fx.filing.PauseInstructions(), sibling.Reference))), int64(0))
		requireStoredFilingInstructionCount(t, fx.filing, fx.s.store, "pause", "",
			fx.app.TaxpayerRef, sibling.Reference, 0)
	}
}

func e3bPausesForRegistration(items []FilingPauseInstruction, registration string) []FilingPauseInstruction {
	out := make([]FilingPauseInstruction, 0, len(items))
	for _, item := range items {
		if item.Registration == registration {
			out = append(out, item)
		}
	}
	return out
}

func TestE3bOpenSuspensionCaseBindsOneTaxTypeAndRejectsSecondPendingCase(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000606", "Sami", "Stone", "vat", "income_tax")
	c := e3bOpenCase(t, fx, "supervisor approval")
	if c.TaxType != "vat" || c.Registration != fx.vat.Reference || c.Taxpayer != fx.app.TaxpayerRef {
		t.Fatalf("opened case binding = %+v", c)
	}
	read := fx.s.request(t, e3bFinalToken, http.MethodGet, e3bCasePath(c.Reference, ""), "", "")
	assertStatus(t, read, http.StatusOK)
	if check := decodeSuspensionCaseCheck(t, read); check.Reference != c.Reference ||
		check.Registration != fx.vat.Reference || check.TaxType != "vat" {
		t.Fatalf("case check read = %+v", check)
	}

	// A second proposal for the locked registration is refused before any row is written.
	second := e3bProposeSuspension(t, fx, fx.vat, "duplicate", nil)
	assertStatus(t, second, http.StatusConflict)
	requireEqual(t, "suspension case rows", scalarInt(t, fx.s.store, `SELECT count(*) FROM suspension_case`), int64(1))
	requireEqual(t, "pending status requests", scalarInt(t, fx.s.store,
		`SELECT count(*) FROM type_registration_status_request WHERE registration = $1 AND decision_state = 'pending'`,
		fx.vat.Reference), int64(0))
	_, err := fx.s.store.Exec(t.Context(),
		`INSERT INTO suspension_case
		 (reference, registration, tax_type, state, revision, supervisor, reason, created_at, updated_at)
		 VALUES ('suspcase-dup', $1, 'vat', 'opened', 1, 'supervisor', 'duplicate', $2, $2)`,
		fx.vat.Reference, fixedInstant)
	if err == nil || !isUniqueViolation(err) {
		t.Fatalf("direct duplicate pending case insert error = %v, want unique violation", err)
	}

	// A distinct tax type still gets its own single-target case.
	sibling := fx.active["income_tax"]
	other := e3bOpenCaseFor(t, fx, sibling, "sibling", nil)
	if other.TaxType != "income_tax" || other.Registration != sibling.Reference || other.Reference == c.Reference {
		t.Fatalf("sibling case binding = %+v", other)
	}
}

func TestE3bSameActorCannotBeFinalChecker(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000607", "Tara", "Tango")
	c := e3bOpenCase(t, fx, "same actor check")
	e3bEvaluate(t, fx, c.Reference)

	sameActor := e3bDecide(t, fx, tokenCheckerA, c.Reference, "approve", "")
	assertStatus(t, sameActor, http.StatusForbidden)
	requireEqual(t, "tax type state after same-actor refusal", e3bRegistrationState(t, fx, fx.vat.Reference), TypeRegistrationStateActive)
	requireEqual(t, "case state after same-actor refusal", e3bCaseState(t, fx, c.Reference), SuspensionCaseStateCleared)

	independent := e3bDecide(t, fx, e3bFinalToken, c.Reference, "approve", "")
	assertStatus(t, independent, http.StatusOK)
	requireEqual(t, "independent approval case state", decodeSuspensionCaseForTest(t, independent).State, SuspensionCaseStateExecuted)
	requireEqual(t, "tax type state after independent approval", e3bRegistrationState(t, fx, fx.vat.Reference), TypeRegistrationStateSuspended)
}

// TestE3bApprovalRefusals posts the final decision on cases whose gates are
// unrecorded, failed by the daily run, or stale: each is refused with 409 and
// the tax type stays active with no suspension history.
func TestE3bApprovalRefusals(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, number, given, family string
		prepare                     func(*testing.T, *e3bFixture, SuspensionCase)
	}{
		{"unrecorded checks", "000000608", "Uma", "Union", func(*testing.T, *e3bFixture, SuspensionCase) {}},
		{"failing open cases check", "000000609", "Vito", "Vine", func(t *testing.T, fx *e3bFixture, c SuspensionCase) {
			t.Helper()
			fx.open.SeedOpenCase(OpenCase{Reference: "audit-open-1", TaxType: "vat", Kind: "audit", State: "open"})
			evaluated := e3bRunDailyCheck(t, fx, c.Reference, "req-e3b-open-audit")
			requireEqual(t, "open cases outcome", e3bFindCheck(t, evaluated.Checks, SuspensionCheckOpenCases).Outcome,
				SuspensionCheckFailed)
		}},
		{"stale check records", "000000610", "Wade", "Whiskey", func(t *testing.T, fx *e3bFixture, c SuspensionCase) {
			t.Helper()
			e3bEvaluate(t, fx, c.Reference)
			execR7bSQL(t, fx.s,
				`UPDATE suspension_check SET evaluated_at = evaluated_at - interval '2 days' WHERE case_ref = $1`,
				c.Reference)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fx := newE3bFixture(t, tc.number, tc.given, tc.family)
			c := e3bOpenCase(t, fx, tc.name)
			tc.prepare(t, fx, c)
			assertStatus(t, e3bDecide(t, fx, e3bFinalToken, c.Reference, "approve", ""), http.StatusConflict)
			requireEqual(t, "tax type state", e3bRegistrationState(t, fx, fx.vat.Reference), TypeRegistrationStateActive)
			requireEqual(t, "suspension history", scalarInt(t, fx.s.store,
				`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
				fx.vat.Reference, ActionTypeRegistrationSuspended), int64(0))
		})
	}
}

// assertMaintenanceCommandLocked proves the real maintenance command is refused
// while the tax type is locked. The route would otherwise activate an approved
// registration or accept the idempotent activation of an active one.
func assertMaintenanceCommandLocked(t *testing.T, s *testServer, tin, registration string) {
	t.Helper()
	rec := s.request(t, tokenService, http.MethodPost, typeActionPath(tin, registration, "activate"), "{}", "")
	assertStatus(t, rec, http.StatusConflict)
}

// assertMaintenanceCommandAllowed proves the real maintenance command proceeds
// while the tax type is unlocked. Activating an already active registration is
// idempotent and leaves no new rows behind.
func assertMaintenanceCommandAllowed(t *testing.T, s *testServer, tin, registration string) {
	t.Helper()
	rec := s.request(t, tokenService, http.MethodPost, typeActionPath(tin, registration, "activate"), "{}", "")
	assertStatus(t, rec, http.StatusOK)
	if reg := decodeTypeRegistration(t, rec); reg.Reference != registration || reg.State != TypeRegistrationStateActive {
		t.Fatalf("allowed maintenance returned registration %+v, want active %s", reg, registration)
	}
}

// assertTransferCommandLocked proves the real relocation command is refused by
// the active reservation and creates no transfer case.
func assertTransferCommandLocked(t *testing.T, s *testServer, tin, taxpayerRef, caseRef string) {
	t.Helper()
	before := transferCaseCount(t, s, taxpayerRef)
	rec := s.request(t, tokenOwner, http.MethodPost, e5RelocationPath(tin),
		mustJSON(t, RelocationRequest{Address: relocationAddress("HOME"), Reason: "blocked by lock"}), "")
	assertStatus(t, rec, http.StatusConflict)
	issue, ok := findIssue(decodeProblem(t, rec).Errors, pointerActiveReservation)
	if !ok || issue.Reason != reasonReservationConflict || !strings.Contains(issue.Detail, caseRef) {
		t.Fatalf("refused transfer problem = %+v, want reservation conflict naming %s", decodeProblem(t, rec).Errors, caseRef)
	}
	requireEqual(t, "transfer cases after refused relocation", transferCaseCount(t, s, taxpayerRef), before)
}

// assertTransferCommandAllowed proves the real relocation and withdrawal
// commands proceed while unlocked and leave no transfer reservation behind.
func assertTransferCommandAllowed(t *testing.T, s *testServer, tin, taxpayerRef string) {
	t.Helper()
	rec := s.request(t, tokenOwner, http.MethodPost, e5RelocationPath(tin),
		mustJSON(t, RelocationRequest{Address: relocationAddress("HOME"), Reason: "allowed while unlocked"}), "")
	assertStatus(t, rec, http.StatusOK)
	c := decodeTransferCase(t, rec)
	if c.State != TransferStatePending {
		t.Fatalf("allowed transfer state = %q, want pending", c.State)
	}
	requireRows(t, s, "stored allowed transfer case", 1,
		`SELECT count(*) FROM transfer_case WHERE reference = $1 AND taxpayer = $2`, c.Reference, taxpayerRef)
	withdraw := s.request(t, tokenOwner, http.MethodPost, "/api/v1/transfers/"+c.Reference+"/withdraw",
		actionBody(t, 1, "cleanup after allowed check"), "")
	assertStatus(t, withdraw, http.StatusOK)
	requireEqual(t, "transfer reservation after withdrawal", transferReservationCount(t, s, taxpayerRef), int64(0))
}

// assertCorrectionCommandAllowed proves the real correction command (a draft
// revision) proceeds and stores the new revision.
func assertCorrectionCommandAllowed(t *testing.T, s *testServer) {
	t.Helper()
	draft := createDraft(t, s, tokenOwner, "individual", "full", validIndividual())
	rec := s.request(t, tokenOwner, http.MethodPost, revisePath(draft.Reference),
		mustJSON(t, map[string]any{
			"revision": 1, "reason": "correct draft", "profile": validIndividual(),
		}), "")
	assertStatus(t, rec, http.StatusOK)
	if app := decodeApp(t, rec); app.State != StateDraft || app.Revision != 2 {
		t.Fatalf("corrected draft = %+v, want draft revision 2", app)
	}
	requireEqual(t, "corrected draft revision", scalarInt(t, s.store,
		`SELECT revision FROM party_application WHERE reference = $1`, draft.Reference), int64(2))
	cleanup := s.request(t, tokenOwner, http.MethodPost, withdrawPath(draft.Reference),
		actionBody(t, 2, "cleanup corrected draft"), "")
	assertStatus(t, cleanup, http.StatusOK)
}

// assertPaymentCommandAllowed proves the real Accounting payment snapshot
// command proceeds and stores one new snapshot.
func assertPaymentCommandAllowed(t *testing.T, s *testServer, registration string) {
	t.Helper()
	before := scalarInt(t, s.store,
		`SELECT count(*) FROM registration_balance_snapshot WHERE registration = $1`, registration)
	rec := postBalance(t, s, registration, creditBalance("25.00"))
	assertStatus(t, rec, http.StatusOK)
	requireEqual(t, "stored balance snapshots after payment", scalarInt(t, s.store,
		`SELECT count(*) FROM registration_balance_snapshot WHERE registration = $1`, registration), before+1)
}

func TestE3bPendingCaseLocksMaintenanceAndTransferAllowsCorrectionsAndPayments(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000611", "Xena", "Xray")
	c := e3bOpenCase(t, fx, "locking")

	// A conflicting actual maintenance command is refused with the typed lock.
	today := fixedInstant.Format("2006-01-02")
	_, err := fx.s.svc.ProposeTypeStatus(t.Context(), e3bMaker, "req-e3b-lock-status",
		fx.app.Taxpayer.TIN, fx.vat.Reference, TypeStatusProposalRequest{
			Revision:            e3bIntPtr(1),
			ProposedState:       e3bStringPtr(TypeStatusProposalClose),
			Reason:              e3bStringPtr("close while pending"),
			SupportingReference: e3bStringPtr("PLAN-1"),
			EventDate:           e3bStringPtr(today),
		})
	var locked *SuspensionLockedError
	if !errors.As(err, &locked) {
		t.Fatalf("maintenance command error = %v, want SuspensionLockedError", err)
	}
	if locked.CaseReference != c.Reference || locked.TaxType != "vat" || locked.Operation != TaxTypeOperationMaintenance {
		t.Fatalf("maintenance lock = %+v, want case %s on vat", locked, c.Reference)
	}
	requireRows(t, fx.s, "pending type status requests after lock refusal", 0,
		`SELECT count(*) FROM type_registration_status_request WHERE registration = $1 AND decision_state = 'pending'`,
		fx.vat.Reference)

	// The real transfer command is refused by the reservation the case holds.
	assertTransferCommandLocked(t, fx.s, fx.app.Taxpayer.TIN, fx.app.TaxpayerRef, c.Reference)
	requireEqual(t, "registered transfer reservations", scalarInt(t, fx.s.store,
		`SELECT count(*) FROM registration_reservation WHERE taxpayer = $1 AND holder_kind = $2`,
		fx.app.TaxpayerRef, ReservationHolderTransfer), int64(0))

	// Corrections and payments proceed while the case is pending.
	assertCorrectionCommandAllowed(t, fx.s)
	assertPaymentCommandAllowed(t, fx.s, fx.vat.Reference)

	// Database layer: direct configuration and transfer updates are refused.
	e3bAssertSuspensionLockViolation(t, fx,
		`UPDATE type_registration SET state = 'closed' WHERE reference = $1`,
		"direct maintenance update error = %v, want suspension lock violation")
	e3bAssertSuspensionLockViolation(t, fx,
		`UPDATE type_registration SET taxpayer = taxpayer WHERE reference = $1`,
		"direct transfer update error = %v, want suspension lock violation")

	// Rejecting the case through its route closes it and releases both layers.
	reject := e3bDecide(t, fx, e3bFinalToken, c.Reference, "reject", e3fReasonBody(t, "withdrawn maintenance"))
	assertStatus(t, reject, http.StatusOK)
	rejected := decodeSuspensionCaseForTest(t, reject)
	if rejected.State != SuspensionCaseStateRejected || rejected.ClosedAt == nil {
		t.Fatalf("rejected case = %+v", rejected)
	}
	assertMaintenanceCommandAllowed(t, fx.s, fx.app.Taxpayer.TIN, fx.vat.Reference)
	assertTransferCommandAllowed(t, fx.s, fx.app.Taxpayer.TIN, fx.app.TaxpayerRef)
	assertCorrectionCommandAllowed(t, fx.s)
	assertPaymentCommandAllowed(t, fx.s, fx.vat.Reference)
	e3bAssertDirectUpdateAllowed(t, fx, `UPDATE type_registration SET updated_at = updated_at WHERE reference = $1`,
		"maintenance update after rejection = %v, want nil")
	e3bAssertDirectUpdateAllowed(t, fx, `UPDATE type_registration SET taxpayer = taxpayer WHERE reference = $1`,
		"transfer update after rejection = %v, want nil")
}

func e3bAssertOperationsAllowed(t *testing.T, fx *e3bFixture, operations []TaxTypeOperation, phase string) {
	t.Helper()
	for _, operation := range operations {
		switch operation {
		case TaxTypeOperationMaintenance:
			assertMaintenanceCommandAllowed(t, fx.s, fx.app.Taxpayer.TIN, fx.vat.Reference)
		case TaxTypeOperationTransfer:
			assertTransferCommandAllowed(t, fx.s, fx.app.Taxpayer.TIN, fx.app.TaxpayerRef)
		case TaxTypeOperationCorrection:
			assertCorrectionCommandAllowed(t, fx.s)
		case TaxTypeOperationPayment:
			assertPaymentCommandAllowed(t, fx.s, fx.vat.Reference)
		default:
			t.Fatalf("%s operation %q has no real command assertion", phase, operation)
		}
	}
}

func e3bAssertSuspensionLockViolation(t *testing.T, fx *e3bFixture, query, message string) {
	t.Helper()
	_, err := fx.s.store.Exec(t.Context(), query, fx.vat.Reference)
	if err == nil || !isSuspensionLockViolation(err) {
		t.Fatalf(message, err)
	}
}

func e3bAssertDirectUpdateAllowed(t *testing.T, fx *e3bFixture, query, message string) {
	t.Helper()
	if _, err := fx.s.store.Exec(t.Context(), query, fx.vat.Reference); err != nil {
		t.Fatalf(message, err)
	}
}

func TestE3bBalanceRouting(t *testing.T) {
	t.Parallel()
	t.Run("credit routes refund", func(t *testing.T) {
		t.Parallel()
		fx := newE3bFixture(t, "000000612", "Yara", "Yankee")
		seedBalance(t, fx.s, fx.vat.Reference, creditBalance("25.00"))
		c := e3bOpenCase(t, fx, "credit")
		evaluated := e3bEvaluate(t, fx, c.Reference)
		if evaluated.State != SuspensionCaseStateCleared {
			t.Fatalf("credit case state = %q, want cleared", evaluated.State)
		}
		e3bAssertBalanceRoute(t, fx, evaluated, e3bBalanceExpectation{
			route: SuspensionRouteRefund, destination: SuspensionTaskDestinationAccounting,
			action: SuspensionTaskActionRefund, notices: 1, accounting: 1,
		})
	})
	t.Run("debit below 30 days routes collection", func(t *testing.T) {
		t.Parallel()
		fx := newE3bFixture(t, "000000613", "Zane", "Zulu")
		notice := fixedInstant.AddDate(0, 0, -5).Format("2006-01-02")
		seedBalance(t, fx.s, fx.vat.Reference, unpaidDebit("10.00", notice))
		c := e3bOpenCase(t, fx, "debit")
		evaluated := e3bEvaluate(t, fx, c.Reference)
		if evaluated.State != SuspensionCaseStateCleared {
			t.Fatalf("debit case state = %q, want cleared", evaluated.State)
		}
		e3bAssertBalanceRoute(t, fx, evaluated, e3bBalanceExpectation{
			route: SuspensionRouteCollection, destination: SuspensionTaskDestinationCollection,
			action: SuspensionTaskActionCollection, notices: 1, accounting: 0,
		})
	})
}

type e3bBalanceExpectation struct {
	route, destination, action string
	notices, accounting        int64
}

func e3bAssertBalanceRoute(t *testing.T, fx *e3bFixture, evaluated SuspensionCase, want e3bBalanceExpectation) {
	t.Helper()
	check := e3bFindCheck(t, evaluated.Checks, SuspensionCheckBalances)
	if check.Detail["route"] != want.route || check.Detail["destination"] != want.destination {
		t.Fatalf("balance detail = %+v, want route %s destination %s", check.Detail, want.route, want.destination)
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM task_notice WHERE destination = $1 AND action = $2`,
		want.destination, want.action); got != want.notices {
		t.Fatalf("%s instructions = %d, want %d", want.action, got, want.notices)
	}
	if got := e3bTaskCount(t, fx, SuspensionTaskDestinationAccounting); got != want.accounting {
		t.Fatalf("refund instructions = %d, want %d", got, want.accounting)
	}
	if got := scalarInt(t, fx.s.store, `SELECT count(*) FROM refund_payout`); got != 0 {
		t.Fatalf("refund payout rows = %d, want 0", got)
	}
}

func TestE3bExecutionAtomicity(t *testing.T) {
	t.Parallel()
	t.Run("notification failure", func(t *testing.T) {
		t.Parallel()
		fx := newE3bFixture(t, "000000614", "Amy", "Alpha")
		c := e3bOpenCase(t, fx, "atomic notification")
		e3bEvaluate(t, fx, c.Reference)
		execR7bSQL(t, fx.s, `CREATE FUNCTION fail_e3b_exec_notice() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.event_type = 'io.civiclevy.registry.suspension_executed' THEN
				RAISE EXCEPTION 'forced execution notification failure';
			END IF;
			RETURN NEW;
		END; $$`)
		execR7bSQL(t, fx.s, `CREATE TRIGGER fail_e3b_exec_notice BEFORE INSERT ON domain_events_outbox
			FOR EACH ROW EXECUTE FUNCTION fail_e3b_exec_notice()`)
		e3bAssertApprovalFails(t, fx, c, "req-e3b-atomic-notice", "approval with failing notification = nil error, want error")
		dropTrigger(t, fx.s, "fail_e3b_exec_notice", "domain_events_outbox")
		e3bAssertExecutionRolledBack(t, fx, c, 0)
		e3bRetryApprovalAfterTriggerDrop(t, fx, c, "req-e3b-atomic-retry")
		if got := e3bRegistrationState(t, fx, fx.vat.Reference); got != TypeRegistrationStateSuspended {
			t.Fatalf("tax type state after retry = %q, want suspended", got)
		}
	})
	t.Run("filing failure", func(t *testing.T) {
		t.Parallel()
		fx := newE3bFixture(t, "000000615", "Brian", "Bravo")
		c := e3bOpenCase(t, fx, "atomic filing")
		e3bEvaluate(t, fx, c.Reference)
		execR7bSQL(t, fx.s, `CREATE FUNCTION fail_e3b_pause_insert() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			RAISE EXCEPTION 'forced filing pause failure';
		END; $$`)
		execR7bSQL(t, fx.s, `CREATE TRIGGER fail_e3b_pause_insert BEFORE INSERT ON filing_instruction
			FOR EACH ROW EXECUTE FUNCTION fail_e3b_pause_insert()`)
		e3bAssertApprovalFails(t, fx, c, "req-e3b-atomic-filing", "approval with failing filing instruction = nil error, want error")
		dropTrigger(t, fx.s, "fail_e3b_pause_insert", "filing_instruction")
		e3bAssertExecutionRolledBack(t, fx, c, 0)
		e3bRetryApprovalAfterTriggerDrop(t, fx, c, "req-e3b-atomic-filing-retry")
		if got := len(e3bPausesForRegistration(fx.filing.PauseInstructions(), fx.vat.Reference)); got != 1 {
			t.Fatalf("filing instructions after retry = %d, want 1", got)
		}
		requireStoredFilingInstructionCount(t, fx.filing, fx.s.store, "pause", c.Reference,
			fx.app.TaxpayerRef, fx.vat.Reference, 1)
	})
}

func e3bAssertApprovalFails(t *testing.T, fx *e3bFixture, c SuspensionCase, requestID, message string) {
	t.Helper()
	if _, err := fx.s.svc.ApproveSuspensionCase(t.Context(), e3bFinalChecker, requestID,
		c.Reference, SuspensionCaseDecisionRequest{}); err == nil {
		t.Fatal(message)
	}
}

func e3bAssertExecutionRolledBack(t *testing.T, fx *e3bFixture, c SuspensionCase, wantFilingInstructions int64) {
	t.Helper()
	if got := e3bCaseState(t, fx, c.Reference); got != SuspensionCaseStateCleared {
		t.Fatalf("case state after failed execution = %q, want cleared", got)
	}
	if got := e3bRegistrationState(t, fx, fx.vat.Reference); got != TypeRegistrationStateActive {
		t.Fatalf("tax type state after failed execution = %q, want active", got)
	}
	if got, err := fx.filing.StoredInstructionCount(t.Context(), fx.s.store,
		"pause", c.Reference, "", ""); err != nil || got != wantFilingInstructions {
		t.Fatalf("filing instructions after rollback = %d, %v; want %d", got, err, wantFilingInstructions)
	}
	if got := e3bOutboxCount(t, fx, outbox.ActionSuspensionExecuted); got != 0 {
		t.Fatalf("execution notices after rollback = %d, want 0", got)
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
		fx.vat.Reference, ActionTypeRegistrationSuspended); got != 0 {
		t.Fatalf("suspension history rows after rollback = %d, want 0", got)
	}
}

func e3bRetryApprovalAfterTriggerDrop(t *testing.T, fx *e3bFixture, c SuspensionCase, requestID string) {
	t.Helper()
	if _, err := fx.s.svc.ApproveSuspensionCase(t.Context(), e3bFinalChecker, requestID,
		c.Reference, SuspensionCaseDecisionRequest{}); err != nil {
		t.Fatalf("retry after dropping trigger: %v", err)
	}
}

func TestE3bConcurrentFinalApprovalsExecuteOnce(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000616", "Cara", "Charlie")
	c := e3bOpenCase(t, fx, "concurrent approvals")
	e3bEvaluate(t, fx, c.Reference)

	start := make(chan struct{})
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for i, actor := range []auth.Principal{e3bFinalChecker, e3bOtherChecker} {
		wg.Add(1)
		go func(index int, actor auth.Principal) {
			defer wg.Done()
			<-start
			_, err := fx.s.svc.ApproveSuspensionCase(t.Context(), actor,
				fmt.Sprintf("req-e3b-concurrent-%d", index), c.Reference, SuspensionCaseDecisionRequest{})
			errs <- err
		}(i, actor)
	}
	close(start)
	wg.Wait()
	close(errs)
	successes := 0
	for err := range errs {
		if err == nil {
			successes++
			continue
		}
		var closed *SuspensionCaseClosedError
		if !errors.As(err, &closed) {
			t.Fatalf("concurrent approval error = %v, want SuspensionCaseClosedError", err)
		}
	}
	if successes != 1 {
		t.Fatalf("successful concurrent approvals = %d, want 1", successes)
	}
	if got := e3bCaseState(t, fx, c.Reference); got != SuspensionCaseStateExecuted {
		t.Fatalf("case state = %q, want executed", got)
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
		fx.vat.Reference, ActionTypeRegistrationSuspended); got != 1 {
		t.Fatalf("suspension transitions = %d, want 1", got)
	}
	if got := len(e3bPausesForRegistration(fx.filing.PauseInstructions(), fx.vat.Reference)); got != 1 {
		t.Fatalf("filing pause instructions = %d, want 1", got)
	}
	requireStoredFilingInstructionCount(t, fx.filing, fx.s.store, "pause", c.Reference,
		fx.app.TaxpayerRef, fx.vat.Reference, 1)
	if got := e3bOutboxCount(t, fx, outbox.ActionSuspensionExecuted); got != 1 {
		t.Fatalf("owner notices = %d, want 1", got)
	}
	if got := e3bRegistrationState(t, fx, fx.vat.Reference); got != TypeRegistrationStateSuspended {
		t.Fatalf("tax type state = %q, want suspended", got)
	}
}

// TestE3bCloseWithoutSuspension closes an open case through the reject and
// withdraw routes. Each leaves the type active, releases its lock, records the
// closure in history and clearance, and refuses a later final decision.
func TestE3bCloseWithoutSuspension(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, action, state, history, reason string
	}{
		{"reject", "reject", SuspensionCaseStateRejected, ActionSuspensionCaseRejected, "not required"},
		{"withdraw", "withdraw", SuspensionCaseStateWithdrawn, ActionSuspensionCaseWithdrawn, "owner withdrew"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fx := newE3bFixture(t, "000000617", "Dina", "Delta")
			c := e3bOpenCase(t, fx, "close without suspension")
			path := e3bCasePath(c.Reference, tc.action)
			refusals := []struct {
				name, token, body string
				status            int
			}{
				{"missing reason", e3bFinalToken, `{}`, http.StatusUnprocessableEntity},
				{"stale revision", e3bFinalToken, mustJSON(t, map[string]any{"revision": 9, "reason": tc.reason}), http.StatusConflict},
				{"maker", tokenMakerA, e3fReasonBody(t, tc.reason), http.StatusForbidden},
				{"out of office checker", tokenCheckerB, e3fReasonBody(t, tc.reason), http.StatusNotFound},
			}
			for _, refusal := range refusals {
				rec := fx.s.request(t, refusal.token, http.MethodPost, path, refusal.body, "")
				if rec.Code != refusal.status {
					t.Fatalf("%s %s status = %d (%s), want %d", tc.action, refusal.name, rec.Code, rec.Body.String(), refusal.status)
				}
				requireEqual(t, refusal.name+" leaves case open", e3bCaseState(t, fx, c.Reference), SuspensionCaseStateOpened)
			}
			assertStatus(t, fx.s.request(t, e3bFinalToken, http.MethodPost, path+"?x=1", e3fReasonBody(t, tc.reason), ""),
				http.StatusBadRequest)
			assertStatus(t, fx.s.request(t, e3bFinalToken, http.MethodGet, path, "", ""), http.StatusMethodNotAllowed)
			assertStatus(t, fx.s.request(t, e3bFinalToken, http.MethodPost, e3bCasePath("suspcase-missing", tc.action),
				e3fReasonBody(t, tc.reason), ""), http.StatusNotFound)

			rec := fx.s.request(t, e3bFinalToken, http.MethodPost, path,
				mustJSON(t, map[string]any{"revision": c.Revision, "reason": tc.reason}), "")
			assertStatus(t, rec, http.StatusOK)
			closed := decodeSuspensionCaseForTest(t, rec)
			if closed.State != tc.state || closed.ClosedAt == nil || closed.FinalChecker != "principal-checker-fields" {
				t.Fatalf("closed case = %+v", closed)
			}
			stored := e3bStoredCase(t, fx, c.Reference)
			requireEqual(t, "stored case state", stored.State, tc.state)
			requireEqual(t, "stored case revision", stored.Revision, c.Revision+1)
			requireEqual(t, "closure history rows", scalarInt(t, fx.s.store,
				`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2 AND reason = $3`,
				fx.vat.Reference, tc.history, tc.reason), int64(1))
			requireEqual(t, "case reservations", scalarInt(t, fx.s.store,
				`SELECT count(*) FROM registration_reservation WHERE holder_id = $1`, c.Reference), int64(0))
			e3bAssertOperationsAllowed(t, fx, []TaxTypeOperation{TaxTypeOperationMaintenance, TaxTypeOperationTransfer}, "after "+tc.action)
			assertStatus(t, fx.s.request(t, e3bFinalToken, http.MethodPost, path, e3fReasonBody(t, "again"), ""),
				http.StatusConflict)
			e3bAssertNoSuspensionEffects(t, fx, tc.name, c.Reference)

			// The released registration takes a fresh suspension proposal.
			assertStatus(t, e3bProposeSuspension(t, fx, fx.vat, "fresh request", nil), http.StatusOK)
		})
	}
}

func e3bAssertNoSuspensionEffects(t *testing.T, fx *e3bFixture, name, caseRef string) {
	t.Helper()
	if got := e3bRegistrationState(t, fx, fx.vat.Reference); got != TypeRegistrationStateActive {
		t.Fatalf("tax type state = %q, want active", got)
	}
	if got := e3bOutboxCount(t, fx, outbox.ActionSuspensionExecuted); got != 0 {
		t.Fatalf("execution notices = %d, want 0", got)
	}
	if got := scalarInt(t, fx.s.store, `SELECT count(*) FROM task_notice`); got != 0 {
		t.Fatalf("task notices = %d, want 0", got)
	}
	if got, err := fx.filing.StoredInstructionCount(t.Context(), fx.s.store,
		"pause", "", "", ""); err != nil || got != 0 {
		t.Fatalf("filing instructions = %d, %v; want 0", got, err)
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
		fx.vat.Reference, ActionTypeRegistrationSuspended); got != 0 {
		t.Fatalf("suspension history rows = %d, want 0", got)
	}
	if len(fx.filing.PauseInstructions()) != 0 {
		t.Fatalf("filing adapter pauses = %+v, want none", fx.filing.PauseInstructions())
	}
	after := e3bDecide(t, fx, e3bFinalToken, caseRef, "approve", "")
	if after.Code != http.StatusConflict {
		t.Fatalf("approval after %s status = %d (%s), want 409", name, after.Code, after.Body.String())
	}
}

func TestE3bBusinessDayHelperWeekendsHolidaysAndInjectedClock(t *testing.T) {
	t.Parallel()
	friday := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	saturday := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	sunday := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	monday := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	tuesday := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	holidays := map[string]bool{"2026-12-14": true}

	if IsBusinessDay(friday, nil) != true || IsBusinessDay(saturday, nil) ||
		IsBusinessDay(sunday, nil) || IsBusinessDay(monday, nil) != true {
		t.Fatal("weekend classification mismatch")
	}
	if IsBusinessDay(monday, holidays) {
		t.Fatal("holiday classified as business day")
	}
	if got := AddBusinessDays(friday, 1, nil); !got.Equal(monday) {
		t.Fatalf("Friday + 1 business day = %v, want %v", got, monday)
	}
	if got := AddBusinessDays(friday, 2, nil); !got.Equal(tuesday) {
		t.Fatalf("Friday + 2 business days = %v, want %v", got, tuesday)
	}
	if got := AddBusinessDays(friday, 1, holidays); !got.Equal(tuesday) {
		t.Fatalf("Friday + 1 business day over holiday = %v, want %v", got, tuesday)
	}
	if got := AddBusinessDays(friday, 0, nil); !got.Equal(friday) {
		t.Fatalf("zero business days = %v, want start", got)
	}
	if ExceedsBusinessDays(friday, tuesday, 2, nil) {
		t.Fatal("exact 2-business-day boundary reported as exceeded")
	}
	if !ExceedsBusinessDays(friday, tuesday.Add(time.Nanosecond), 2, nil) {
		t.Fatal("one nanosecond beyond 2 business days not reported as exceeded")
	}
	// The helper takes the injected clock instant rather than reading wall time.
	clk := &mutableClock{at: friday}
	if got := AddBusinessDays(clk.Now(), 2, nil); !got.Equal(tuesday) {
		t.Fatalf("injected clock + 2 business days = %v, want %v", got, tuesday)
	}
}

func TestE3bSuspensionErrorsAndEdgeBranches(t *testing.T) {
	t.Parallel()

	// Zero-value service methods fail cleanly rather than panicking.
	e3bAssertZeroServiceErrors(t)

	fx := newE3bFixture(t, "000000618", "Eli", "Echo")
	c := e3bOpenCase(t, fx, "edge cases")

	// Recording a gate requires a checker or service in the party's office.
	e3bAssertGateAuthorityErrors(t, fx, c)

	// Missing references report not found on every case route.
	e3bAssertMissingCaseErrors(t, fx)

	// Approve with stale revision, then a closed case refuses gates and closures.
	e3bAssertApproveStaleAndClosedCase(t, fx, c)
}

func e3bAssertZeroServiceErrors(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	var zero Service
	if _, err := zero.ApproveSuspensionCase(ctx, e3bFinalChecker, "req", "ref", SuspensionCaseDecisionRequest{}); err == nil {
		t.Fatal("zero service approve = nil error, want error")
	}
	if _, err := zero.RejectSuspensionCase(ctx, e3bFinalChecker, "req", "ref", SuspensionCaseDecisionRequest{}); err == nil {
		t.Fatal("zero service reject = nil error, want error")
	}
}

func e3bAssertGateAuthorityErrors(t *testing.T, fx *e3bFixture, c SuspensionCase) {
	t.Helper()
	path := e3bCasePath(c.Reference, "checks/"+SuspensionCheckOpenCases)
	for _, tc := range []struct {
		name, token string
		status      int
	}{
		{"maker", tokenMakerA, http.StatusForbidden},
		{"out of office checker", tokenCheckerB, http.StatusNotFound},
		{"owner", tokenOwner, http.StatusForbidden},
	} {
		rec := fx.s.request(t, tc.token, http.MethodPost, path, `{"outcome":"passed"}`, "")
		if rec.Code != tc.status {
			t.Fatalf("%s gate status = %d (%s), want %d", tc.name, rec.Code, rec.Body.String(), tc.status)
		}
	}
	requireEqual(t, "checks after refused gates", scalarInt(t, fx.s.store,
		`SELECT count(*) FROM suspension_check WHERE case_ref = $1`, c.Reference), int64(0))
}

func e3bAssertMissingCaseErrors(t *testing.T, fx *e3bFixture) {
	t.Helper()
	missing := "suspcase-missing"
	assertStatus(t, fx.s.request(t, e3bFinalToken, http.MethodGet, e3bCasePath(missing, ""), "", ""), http.StatusNotFound)
	for _, action := range []string{"checks/" + SuspensionCheckBalances, "approve", "reject", "withdraw"} {
		body := e3fReasonBody(t, "missing")
		if action == "checks/"+SuspensionCheckBalances {
			body = `{"outcome":"passed"}`
		}
		rec := fx.s.request(t, e3bFinalToken, http.MethodPost, e3bCasePath(missing, action), body, "")
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s on missing case status = %d (%s), want 404", action, rec.Code, rec.Body.String())
		}
	}
}

func e3bAssertApproveStaleAndClosedCase(t *testing.T, fx *e3bFixture, c SuspensionCase) {
	t.Helper()
	cleared := e3bEvaluate(t, fx, c.Reference)
	assertStatus(t, e3bDecide(t, fx, e3bFinalToken, c.Reference, "approve",
		mustJSON(t, map[string]any{"revision": 99})), http.StatusConflict)
	requireEqual(t, "case after stale approval", e3bCaseState(t, fx, c.Reference), SuspensionCaseStateCleared)
	withdraw := e3bDecide(t, fx, e3bFinalToken, c.Reference, "withdraw",
		mustJSON(t, map[string]any{"revision": cleared.Revision, "reason": "withdraw"}))
	assertStatus(t, withdraw, http.StatusOK)
	requireEqual(t, "withdrawn case state", decodeSuspensionCaseForTest(t, withdraw).State, SuspensionCaseStateWithdrawn)
	assertStatus(t, fx.s.request(t, e3bFinalToken, http.MethodPost,
		e3bCasePath(c.Reference, "checks/"+SuspensionCheckOpenCases), `{"outcome":"passed"}`, ""), http.StatusConflict)
	assertStatus(t, e3bDecide(t, fx, e3bFinalToken, c.Reference, "reject", e3fReasonBody(t, "again")), http.StatusConflict)
}

func TestE3bSuspensionAdaptersStoreAndHelperEdges(t *testing.T) {
	t.Parallel()

	e3bAssertOpenCasesAdapterEdges(t)
	e3bAssertBalanceAdapterEdges(t)
	e3bAssertFilingAdapterEdges(t)
	e3bAssertBalanceRoutingAndStateHelpers(t)
	e3bAssertCheckValidationAndNilAdapters(t)
}

func e3bAssertOpenCasesAdapterEdges(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	openAdapter := NewLocalOpenCasesAdapter()
	if _, err := openAdapter.OpenCases(ctx, OpenCasesQuery{}); err == nil {
		t.Fatal("open cases with empty tax type = nil error, want error")
	}
	openAdapter.SeedOpenCase(OpenCase{Reference: "c1", TaxType: "vat", State: "open"})
	openAdapter.SeedOpenCase(OpenCase{Reference: "c2", TaxType: "vat", State: "open"})
	items, err := openAdapter.OpenCases(ctx, OpenCasesQuery{TaxType: "vat"})
	if err != nil || len(items) != 2 {
		t.Fatalf("open cases = %+v, %v", items, err)
	}
	openAdapter.CloseOpenCase("vat", "c1")
	items, err = openAdapter.OpenCases(ctx, OpenCasesQuery{TaxType: "vat"})
	if err != nil || len(items) != 1 || items[0].Reference != "c2" {
		t.Fatalf("open cases after close = %+v, %v", items, err)
	}
}

func e3bAssertBalanceAdapterEdges(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	q := BalanceQuery{Registration: "vat-1", TaxType: "vat", Currency: "ABC", Cutoff: fixedInstant, FractionalDigits: 2}
	if _, err := NewLocalBalanceAdapter(nil).Balance(ctx, q); !errors.Is(err, errMissingBalance) {
		t.Fatalf("balance without a store = %v", err)
	}
}

func e3bAssertFilingAdapterEdges(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	filingAdapter := newSuspensionFilingAdapter()
	if _, err := filingAdapter.UnpostedReturns(ctx, UnpostedReturnsQuery{}); err == nil {
		t.Fatal("unposted returns with empty tax type = nil error, want error")
	}
	filingAdapter.SeedUnpostedReturn("tax", "vat", UnpostedReturn{Obligation: "o1", UnpostedAt: fixedInstant})
	filingAdapter.SeedUnpostedReturn("tax", "vat", UnpostedReturn{Obligation: "o2", UnpostedAt: fixedInstant})
	filingAdapter.MarkPosted("tax", "vat", "o1")
	posted, err := filingAdapter.UnpostedReturns(ctx, UnpostedReturnsQuery{Taxpayer: "tax", TaxType: "vat"})
	if err != nil || len(posted) != 1 || posted[0].Obligation != "o2" {
		t.Fatalf("unposted after marking posted = %+v, %v", posted, err)
	}
	if err := filingAdapter.PauseTaxType(ctx, nil, FilingPauseInstruction{}); err == nil {
		t.Fatal("pause with nil transaction = nil error, want error")
	}
}

func e3bAssertBalanceRoutingAndStateHelpers(t *testing.T) {
	t.Helper()
	for _, tc := range []struct {
		balance TaxTypeBalance
		today   string
	}{
		{TaxTypeBalance{Kind: BalanceKindNone, Amount: "5.00"}, "2026-12-15"},
		{TaxTypeBalance{Kind: "unknown"}, "2026-12-15"},
		{TaxTypeBalance{Kind: BalanceKindDebit, Unpaid: true, PaymentNoticeDate: "bad-day"}, "2026-12-15"},
		{TaxTypeBalance{Kind: BalanceKindDebit, Unpaid: true, PaymentNoticeDate: "2026-11-15"}, "bad-day"},
	} {
		if _, err := DecideBalanceRoute(tc.balance, tc.today, 30); err == nil {
			t.Fatalf("DecideBalanceRoute(%+v, %q) = nil error, want error", tc.balance, tc.today)
		}
	}
	if decision, err := DecideBalanceRoute(TaxTypeBalance{Kind: BalanceKindNone, Amount: "0.00"}, "2026-12-15", 30); err != nil || decision.Route != "" {
		t.Fatalf("zero balance route = %+v, %v", decision, err)
	}
	if !IsPendingSuspensionCaseState(SuspensionCaseStateOpened) || IsPendingSuspensionCaseState(SuspensionCaseStateExecuted) {
		t.Fatal("pending state classification mismatch")
	}
	if !IsTerminalSuspensionCaseState(SuspensionCaseStateExecuted) || IsTerminalSuspensionCaseState(SuspensionCaseStateOpened) {
		t.Fatal("terminal state classification mismatch")
	}
}

func e3bAssertCheckValidationAndNilAdapters(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	if err := ValidateSuspensionChecks([]SuspensionCheck{
		{Kind: SuspensionCheckOpenCases, Outcome: SuspensionCheckPassed, EvaluatedAt: e3bTimePtr(fixedInstant.Add(time.Hour))},
		{Kind: SuspensionCheckUnpostedReturns, Outcome: SuspensionCheckPassed, EvaluatedAt: e3bTimePtr(fixedInstant)},
		{Kind: SuspensionCheckBalances, Outcome: SuspensionCheckPassed, EvaluatedAt: e3bTimePtr(fixedInstant)},
	}, fixedInstant, time.Hour); !errors.As(err, new(*SuspensionCheckStaleError)) {
		t.Fatalf("future check timestamp = %v, want stale error", err)
	}
	if err := ValidateSuspensionChecks([]SuspensionCheck{
		{Kind: SuspensionCheckOpenCases, Outcome: SuspensionCheckPassed, EvaluatedAt: e3bTimePtr(fixedInstant)},
		{Kind: SuspensionCheckUnpostedReturns, Outcome: SuspensionCheckPassed},
		{Kind: SuspensionCheckBalances, Outcome: SuspensionCheckPassed, EvaluatedAt: e3bTimePtr(fixedInstant)},
	}, fixedInstant, 0); !errors.As(err, new(*SuspensionCheckStaleError)) {
		t.Fatalf("missing check timestamp = %v, want stale error", err)
	}
	key := SuspensionTaskIdempotencyKey("case", "retry", "dest", "act")
	if key != SuspensionTaskIdempotencyKey("case", "retry", "dest", "act") {
		t.Fatalf("task idempotency key is not deterministic: %q", key)
	}
	svc := &Service{}
	if _, err := svc.evaluateOpenCasesCheck(ctx, &SuspensionCase{TaxType: "vat"}, typeActionContext{}); err == nil {
		t.Fatal("nil open cases adapter = nil error, want error")
	}
	if _, err := svc.evaluateUnpostedReturnsCheck(ctx, nil, e3bFinalChecker, "req", &SuspensionCase{}, typeActionContext{}, fixedInstant); err == nil {
		t.Fatal("nil filing adapter = nil error, want error")
	}
	if check, err := svc.evaluateBalancesCheck(ctx, nil, &SuspensionCase{}, typeActionContext{}, fixedInstant); err != nil || check.Outcome != SuspensionCheckFailed || check.Detail["reason"] != balanceUnavailable {
		t.Fatalf("nil balance adapter = %+v, %v", check, err)
	}
}

func TestE3bSuspensionAdapterErrorsPropagate(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	boom := errors.New("adapter down")
	data := typeActionContext{taxpayer: TaxpayerSummary{Reference: "tax", TIN: "000000001"}}

	if _, err := (&Service{openCases: e3bFailingOpenCases{err: boom}}).evaluateOpenCasesCheck(
		ctx, &SuspensionCase{TaxType: "vat"}, data); !errors.Is(err, boom) {
		t.Fatalf("failing open adapter = %v, want upstream error", err)
	}
	if _, err := (&Service{unpostedReturns: e3bFailingFiling{err: boom}}).evaluateUnpostedReturnsCheck(
		ctx, nil, e3bFinalChecker, "req", &SuspensionCase{TaxType: "vat"}, data, fixedInstant); !errors.Is(err, boom) {
		t.Fatalf("failing filing adapter = %v, want upstream error", err)
	}
	if check, err := (&Service{balances: e3bFailingBalance{err: boom}}).evaluateBalancesCheck(
		ctx, nil, &SuspensionCase{TaxType: "vat"}, data, fixedInstant); err != nil || check.Outcome != SuspensionCheckFailed || check.Detail["reason"] != balanceUnavailable {
		t.Fatalf("failing balance adapter = %+v, %v", check, err)
	}
}

type e3bFailingOpenCases struct{ err error }

func (f e3bFailingOpenCases) OpenCases(context.Context, OpenCasesQuery) ([]OpenCase, error) {
	return nil, f.err
}

type e3bFailingBalance struct{ err error }

func (f e3bFailingBalance) Balance(context.Context, BalanceQuery) (TaxTypeBalance, error) {
	return TaxTypeBalance{}, f.err
}

type e3bFailingFiling struct{ err error }

func (f e3bFailingFiling) UnpostedReturns(context.Context, UnpostedReturnsQuery) ([]UnpostedReturn, error) {
	return nil, f.err
}

func (f e3bFailingFiling) PauseTaxType(context.Context, pgx.Tx, FilingPauseInstruction) error {
	return f.err
}

func e3bTimePtr(value time.Time) *time.Time { return &value }

func TestE3bSuspensionStoreHelperErrorsOnClosedStore(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000619", "Fay", "Foxtrot")
	c := e3bOpenCase(t, fx, "store errors")
	fx.s.store.Close()
	ctx := t.Context()

	if _, _, err := loadSuspensionCase(ctx, fx.s.store, c.Reference, false); err == nil {
		t.Fatal("loadSuspensionCase on closed store = nil error, want error")
	}
	if _, _, err := ActiveReservation(ctx, fx.s.store, fx.app.TaxpayerRef, c.Registration); err == nil {
		t.Fatal("ActiveReservation on closed store = nil error, want error")
	}
	if _, err := pendingSuspensionCaseForRegistration(ctx, fx.s.store, c.Registration); err == nil {
		t.Fatal("pendingSuspensionCaseForRegistration on closed store = nil error, want error")
	}
	if err := insertSuspensionCase(ctx, fx.s.store, c); err == nil {
		t.Fatal("insertSuspensionCase on closed store = nil error, want error")
	}
	if _, err := transitionSuspensionCaseState(ctx, fx.s.store, c.Reference, 1,
		SuspensionCaseStateOpened, SuspensionCaseStateBlocked, fixedInstant); err == nil {
		t.Fatal("transitionSuspensionCaseState on closed store = nil error, want error")
	}
	if _, err := markSuspensionCaseExecuted(ctx, fx.s.store, c.Reference, 1, "checker", "reason", fixedInstant); err == nil {
		t.Fatal("markSuspensionCaseExecuted on closed store = nil error, want error")
	}
	if _, err := closeSuspensionCase(ctx, fx.s.store, suspensionCaseCloseInput{
		reference: c.Reference, revision: 1, fromState: SuspensionCaseStateOpened,
		toState: SuspensionCaseStateRejected, finalChecker: "checker", reason: "reason", now: fixedInstant,
	}); err == nil {
		t.Fatal("closeSuspensionCase on closed store = nil error, want error")
	}
	if err := upsertSuspensionCheck(ctx, fx.s.store, c.Reference,
		SuspensionCheck{Kind: SuspensionCheckOpenCases, Outcome: SuspensionCheckPassed}, fixedInstant); err == nil {
		t.Fatal("upsertSuspensionCheck on closed store = nil error, want error")
	}
	if _, err := loadSuspensionChecks(ctx, fx.s.store, c.Reference); err == nil {
		t.Fatal("loadSuspensionChecks on closed store = nil error, want error")
	}
	if err := fx.s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return fx.s.svc.recordSuspensionTask(ctx, tx, suspensionTaskRoute{
			ClearanceReference: "ref", CaseReference: c.Reference, RetryKey: "r",
			Destination: "d", Action: "a", Deadline: fixedInstant, Now: fixedInstant,
		})
	}); err == nil {
		t.Fatal("recordSuspensionTask on closed store = nil error, want error")
	}
}

func TestE3bSuspensionOpenRequiresActiveTypeAndHandlesRevision(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000620", "Gina", "Golf")
	batch := createLaterTypeBatch(t, fx.s, tokenOwner, fx.app.Taxpayer.TIN,
		map[string]any{"type": "paye", "requested_start": e3bToday(fx)})
	pending := batch.Registrations[0]
	requireEqual(t, "pending type state", pending.State, TypeRegistrationStatePending)
	assertStatus(t, e3bProposeSuspension(t, fx, pending, "not active", nil), http.StatusConflict)

	stale := fx.s.request(t, tokenMakerA, http.MethodPost, typeStatusRequestsPath(fx.app.Taxpayer.TIN, fx.vat.Reference),
		proposeStatusBody(t, fx.vat.Revision+5, TypeStatusProposalSuspended, "stale", nil), "")
	assertStatus(t, stale, http.StatusConflict)
	requireEqual(t, "suspension cases after refusals", scalarInt(t, fx.s.store, `SELECT count(*) FROM suspension_case`), int64(0))

	// A matching revision is accepted and opens a VAT case.
	c := e3bOpenCase(t, fx, "active type")
	requireEqual(t, "case tax type", c.TaxType, "vat")
}
