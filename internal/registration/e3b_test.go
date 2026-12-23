package registration

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

var (
	e3bSupervisor = auth.Principal{
		ID:      domain.PrincipalID("principal-e3b-supervisor"),
		Roles:   []auth.Role{auth.RoleChecker},
		Office:  auth.Office("A"),
		Offices: []auth.Office{"A"},
	}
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
	s        *testServer
	app      Application
	active   map[string]TypeRegistration
	vat      TypeRegistration
	open     *LocalOpenCasesAdapter
	balances *testBalances
	filing   *LocalSuspensionFilingAdapter
}

func e3bStringPtr(value string) *string { return &value }
func e3bIntPtr(value int) *int          { return &value }

func newE3bFixture(t *testing.T, number, given, family string, types ...string) *e3bFixture {
	t.Helper()
	if len(types) == 0 {
		types = []string{"vat"}
	}
	open := NewLocalOpenCasesAdapter()
	balances := newTestBalances()
	filing := NewLocalSuspensionFilingAdapter()
	s := newTestServerWith(t,
		WithOpenCasesPort(open), WithBalancePort(balances), WithSuspensionFilingPort(filing))
	app := approveBusiness(t, s, number, given, family, "500000.00", []any{})
	today := fixedInstant.Format("2006-01-02")
	active := activateTypes(t, s, app.Taxpayer.TIN, today, types...)
	vat, ok := active["vat"]
	if !ok {
		vat = active[types[0]]
	}
	return &e3bFixture{
		s: s, app: app, active: active, vat: vat,
		open: open, balances: balances, filing: filing,
	}
}

func e3bOpenCase(t *testing.T, fx *e3bFixture, reason string) SuspensionCase {
	t.Helper()
	c, err := fx.s.svc.OpenSuspensionCase(t.Context(), e3bSupervisor, "req-e3b-open-"+fx.vat.Reference,
		fx.app.Taxpayer.TIN, fx.vat.Reference, SuspensionCaseRequest{Reason: e3bStringPtr(reason)})
	if err != nil {
		t.Fatalf("open suspension case: %v", err)
	}
	if c.State != SuspensionCaseStateOpened || c.Revision != 1 {
		t.Fatalf("opened case = %+v, want opened revision 1", c)
	}
	return c
}

func e3bEvaluate(t *testing.T, fx *e3bFixture, reference string) SuspensionCase {
	t.Helper()
	c, err := fx.s.svc.EvaluateSuspensionCaseChecks(t.Context(), e3bFinalChecker, "req-e3b-eval", reference)
	if err != nil {
		t.Fatalf("evaluate suspension checks: %v", err)
	}
	return c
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

func TestE3bCase1EscalationBlocksFinalApproval(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000601", "Nora", "North")
	fx.filing.SeedUnpostedReturn(fx.app.TaxpayerRef, "vat", UnpostedReturn{
		Obligation: "vat-2026-11", TaxType: "vat",
		UnpostedAt: fixedInstant.AddDate(0, 0, -5),
	})
	c := e3bOpenCase(t, fx, "seasonal suspension")

	evaluated := e3bEvaluate(t, fx, c.Reference)
	if evaluated.State != SuspensionCaseStateBlocked {
		t.Fatalf("case state after escalation = %q, want blocked", evaluated.State)
	}
	check := e3bFindCheck(t, evaluated.Checks, SuspensionCheckUnpostedReturns)
	if check.Outcome != SuspensionCheckEscalated {
		t.Fatalf("unposted returns outcome = %q, want escalated", check.Outcome)
	}
	if check.EvaluatedAt == nil || !check.EvaluatedAt.Equal(fixedInstant) {
		t.Fatalf("check timestamp = %v, want %v", check.EvaluatedAt, fixedInstant)
	}
	notifications := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM domain_events_outbox
		 WHERE event_type = $1 AND data->>'recipient' = $2 AND data->>'tax_type' = 'vat'`,
		outbox.EventType(outbox.ActionSuspensionReturnEscalated), SuspensionRecipientProcessingManager)
	if notifications != 1 {
		t.Fatalf("processing manager escalation notices = %d, want 1", notifications)
	}

	// Repeated evaluation is idempotent for the escalation notification.
	e3bEvaluate(t, fx, c.Reference)
	if got := e3bOutboxCount(t, fx, outbox.ActionSuspensionReturnEscalated); got != 1 {
		t.Fatalf("escalation notices after repeated evaluation = %d, want 1", got)
	}

	_, err := fx.s.svc.ApproveSuspensionCase(t.Context(), e3bFinalChecker, "req-e3b-approve",
		c.Reference, SuspensionCaseDecisionRequest{})
	var blocked *SuspensionBlockedError
	if !errors.As(err, &blocked) {
		t.Fatalf("final approval error = %v, want SuspensionBlockedError", err)
	}
	if api.Status(err) != 409 {
		t.Fatalf("blocked approval status = %d, want 409", api.Status(err))
	}
	if got := e3bRegistrationState(t, fx, fx.vat.Reference); got != TypeRegistrationStateActive {
		t.Fatalf("tax type state after blocked approval = %q, want active", got)
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
		fx.vat.Reference, ActionTypeRegistrationSuspended); got != 0 {
		t.Fatalf("suspension history rows after blocked approval = %d, want 0", got)
	}
	if got := e3bCaseState(t, fx, c.Reference); got != SuspensionCaseStateBlocked {
		t.Fatalf("case state after blocked approval = %q, want blocked", got)
	}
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
			evaluated := e3bEvaluate(t, fx, c.Reference)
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

func TestE3bCase2UnpaidDebitDrivesEnforcementAndKeepsTypePending(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000603", "Pia", "Pine")
	notice := fixedInstant.AddDate(0, 0, -30).Format("2006-01-02")
	fx.balances.SeedBalance(TaxTypeBalance{
		TaxType: "vat", Amount: "100.00", Kind: BalanceKindDebit,
		Unpaid: true, PaymentNoticeDate: notice,
	})
	c := e3bOpenCase(t, fx, "unpaid debit")
	evaluated := e3bEvaluate(t, fx, c.Reference)
	if evaluated.State != SuspensionCaseStateBlocked {
		t.Fatalf("case state = %q, want blocked", evaluated.State)
	}
	balanceCheck := e3bFindCheck(t, evaluated.Checks, SuspensionCheckBalances)
	if balanceCheck.Outcome != SuspensionCheckEscalated || balanceCheck.Detail["route"] != SuspensionRouteCollection ||
		balanceCheck.Detail["enforcement"] != true {
		t.Fatalf("balances check = %+v, want escalated collection and enforcement", balanceCheck)
	}
	if got := e3bTaskCount(t, fx, SuspensionTaskDestinationEnforcement); got != 1 {
		t.Fatalf("enforcement tasks = %d, want 1", got)
	}
	if got := scalarString(t, fx.s.store,
		`SELECT action FROM task_notice WHERE destination = 'enforcement'`); got != SuspensionTaskActionEnforcement {
		t.Fatalf("enforcement task action = %q", got)
	}
	if got := e3bRegistrationState(t, fx, fx.vat.Reference); got != TypeRegistrationStateActive {
		t.Fatalf("tax type state = %q, want active (pending, not suspended)", got)
	}

	// Repeated evaluation creates no second enforcement task.
	e3bEvaluate(t, fx, c.Reference)
	if got := e3bTaskCount(t, fx, SuspensionTaskDestinationEnforcement); got != 1 {
		t.Fatalf("enforcement tasks after re-evaluation = %d, want 1", got)
	}
	_, err := fx.s.svc.ApproveSuspensionCase(t.Context(), e3bFinalChecker, "req-e3b-approve",
		c.Reference, SuspensionCaseDecisionRequest{})
	var blocked *SuspensionBlockedError
	if !errors.As(err, &blocked) {
		t.Fatalf("approval error = %v, want SuspensionBlockedError", err)
	}
	if got := e3bRegistrationState(t, fx, fx.vat.Reference); got != TypeRegistrationStateActive {
		t.Fatalf("tax type state after blocked approval = %q, want active", got)
	}

}

func TestE3bDebitDay29NoEnforcement(t *testing.T) {
	t.Parallel()
	fx29 := newE3bFixture(t, "000000604", "Quinn", "Quest")
	notice29 := fixedInstant.AddDate(0, 0, -29).Format("2006-01-02")
	fx29.balances.SeedBalance(TaxTypeBalance{
		TaxType: "vat", Amount: "100.00", Kind: BalanceKindDebit,
		Unpaid: true, PaymentNoticeDate: notice29,
	})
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

func TestE3bCase3HappyPathSuspendsOnlyTarget(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000605", "Rami", "River", "vat", "income_tax")
	sibling := fx.active["income_tax"]
	fx.balances.SeedBalance(TaxTypeBalance{TaxType: "vat", Amount: "40.00", Kind: BalanceKindCredit})
	c := e3bOpenCase(t, fx, "all checks clear")

	evaluated := e3bEvaluate(t, fx, c.Reference)
	e3bAssertClearedCase(t, evaluated)
	if got := e3bTaskCount(t, fx, SuspensionTaskDestinationAccounting); got != 1 {
		t.Fatalf("refund instructions = %d, want 1", got)
	}

	executed := e3bApproveClearance(t, fx, c)
	e3bAssertSuspensionExecution(t, fx, c, executed, sibling)
}

func e3bAssertClearedCase(t *testing.T, evaluated SuspensionCase) {
	t.Helper()
	if evaluated.State != SuspensionCaseStateCleared {
		t.Fatalf("evaluated case state = %q, want cleared; checks=%+v", evaluated.State, evaluated.Checks)
	}
	for _, check := range evaluated.Checks {
		if check.Outcome != SuspensionCheckPassed || check.EvaluatedAt == nil {
			t.Fatalf("check %s = %+v, want passed with timestamp", check.Kind, check)
		}
	}
}

func e3bApproveClearance(t *testing.T, fx *e3bFixture, c SuspensionCase) SuspensionCase {
	t.Helper()
	executed, err := fx.s.svc.ApproveSuspensionCase(t.Context(), e3bFinalChecker, "req-e3b-approve",
		c.Reference, SuspensionCaseDecisionRequest{Reason: e3bStringPtr("clearance verified")})
	if err != nil {
		t.Fatalf("final approval: %v", err)
	}
	return executed
}

func e3bAssertSuspensionExecution(t *testing.T, fx *e3bFixture, c, executed SuspensionCase, sibling TypeRegistration) {
	t.Helper()
	if executed.State != SuspensionCaseStateExecuted || executed.FinalChecker != string(e3bFinalChecker.ID) ||
		executed.ExecutedAt == nil {
		t.Fatalf("executed case = %+v", executed)
	}
	if got := e3bRegistrationState(t, fx, fx.vat.Reference); got != TypeRegistrationStateSuspended {
		t.Fatalf("target tax type state = %q, want suspended", got)
	}
	if got := e3bRegistrationState(t, fx, sibling.Reference); got != TypeRegistrationStateActive {
		t.Fatalf("sibling tax type state = %q, want active", got)
	}
	ownerNotices := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM domain_events_outbox
		 WHERE event_type = $1 AND data->>'recipient' = $2 AND data->>'registration_reference' = $3`,
		outbox.EventType(outbox.ActionSuspensionExecuted), "principal-owner", fx.vat.Reference)
	if ownerNotices != 1 {
		t.Fatalf("owner execution notices = %d, want 1", ownerNotices)
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM filing_instruction
		 WHERE case_ref = $1 AND registration = $2 AND tax_type = 'vat' AND instruction = 'pause'`,
		c.Reference, fx.vat.Reference); got != 1 {
		t.Fatalf("filing pause instructions = %d, want 1", got)
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM filing_instruction WHERE registration = $1`, sibling.Reference); got != 0 {
		t.Fatalf("sibling filing instructions = %d, want 0", got)
	}
	if pauses := fx.filing.PauseInstructions(); len(pauses) != 1 || pauses[0].TaxType != "vat" {
		t.Fatalf("filing adapter pauses = %+v, want one VAT pause", pauses)
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
		fx.vat.Reference, ActionTypeRegistrationSuspended); got != 1 {
		t.Fatalf("suspension history rows = %d, want 1", got)
	}
	if got := scalarInt(t, fx.s.store, `SELECT count(*) FROM refund_payout`); got != 0 {
		t.Fatalf("refund payout ledger rows = %d, want 0", got)
	}
}

func TestE3bOpenSuspensionCaseBindsOneTaxTypeAndRejectsSecondPendingCase(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000606", "Sami", "Stone", "vat", "income_tax")
	c := e3bOpenCase(t, fx, "supervisor approval")
	if c.TaxType != "vat" || c.Registration != fx.vat.Reference || c.Supervisor != string(e3bSupervisor.ID) ||
		c.Taxpayer != fx.app.TaxpayerRef {
		t.Fatalf("opened case binding = %+v", c)
	}
	loaded, err := fx.s.svc.GetSuspensionCase(t.Context(), c.Reference)
	if err != nil {
		t.Fatalf("get suspension case: %v", err)
	}
	if loaded.Reference != c.Reference || loaded.Registration != fx.vat.Reference || loaded.TaxType != "vat" {
		t.Fatalf("loaded case = %+v", loaded)
	}

	_, err = fx.s.svc.OpenSuspensionCase(t.Context(), e3bSupervisor, "req-e3b-open-dup",
		fx.app.Taxpayer.TIN, fx.vat.Reference, SuspensionCaseRequest{Reason: e3bStringPtr("duplicate")})
	var locked *SuspensionLockedError
	if !errors.As(err, &locked) {
		t.Fatalf("second pending case error = %v, want SuspensionLockedError", err)
	}
	if got := scalarInt(t, fx.s.store, `SELECT count(*) FROM suspension_case`); got != 1 {
		t.Fatalf("suspension case rows = %d, want 1", got)
	}
	_, err = fx.s.store.Exec(t.Context(),
		`INSERT INTO suspension_case
		 (reference, registration, tax_type, state, revision, supervisor, reason, created_at, updated_at)
		 VALUES ('suspcase-dup', $1, 'vat', 'opened', 1, 'supervisor', 'duplicate', $2, $2)`,
		fx.vat.Reference, fixedInstant)
	if err == nil || !isUniqueViolation(err) {
		t.Fatalf("direct duplicate pending case insert error = %v, want unique violation", err)
	}

	// A distinct tax type still gets its own single-target case.
	sibling := fx.active["income_tax"]
	other, err := fx.s.svc.OpenSuspensionCase(t.Context(), e3bSupervisor, "req-e3b-open-sibling",
		fx.app.Taxpayer.TIN, sibling.Reference, SuspensionCaseRequest{Reason: e3bStringPtr("sibling")})
	if err != nil {
		t.Fatalf("open sibling case: %v", err)
	}
	if other.TaxType != "income_tax" || other.Registration != sibling.Reference || other.Reference == c.Reference {
		t.Fatalf("sibling case binding = %+v", other)
	}
}

func TestE3bSameActorCannotBeFinalChecker(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000607", "Tara", "Tango")
	c := e3bOpenCase(t, fx, "same actor check")
	e3bEvaluate(t, fx, c.Reference)

	_, err := fx.s.svc.ApproveSuspensionCase(t.Context(), e3bSupervisor, "req-e3b-same",
		c.Reference, SuspensionCaseDecisionRequest{})
	var sameActor *SuspensionSameActorError
	if !errors.As(err, &sameActor) {
		t.Fatalf("same-actor approval error = %v, want SuspensionSameActorError", err)
	}
	if api.Status(err) != 403 {
		t.Fatalf("same-actor approval status = %d, want 403", api.Status(err))
	}
	if got := e3bRegistrationState(t, fx, fx.vat.Reference); got != TypeRegistrationStateActive {
		t.Fatalf("tax type state after same-actor refusal = %q, want active", got)
	}
	if got := e3bCaseState(t, fx, c.Reference); got != SuspensionCaseStateCleared {
		t.Fatalf("case state after same-actor refusal = %q, want cleared", got)
	}

	executed, err := fx.s.svc.ApproveSuspensionCase(t.Context(), e3bFinalChecker, "req-e3b-independent",
		c.Reference, SuspensionCaseDecisionRequest{})
	if err != nil {
		t.Fatalf("independent approval: %v", err)
	}
	if executed.State != SuspensionCaseStateExecuted {
		t.Fatalf("independent approval case = %+v", executed)
	}
	if got := e3bRegistrationState(t, fx, fx.vat.Reference); got != TypeRegistrationStateSuspended {
		t.Fatalf("tax type state after independent approval = %q, want suspended", got)
	}
}

func TestE3bApprovalRefusals(t *testing.T) {
	t.Parallel()
	t.Run("unrecorded checks", func(t *testing.T) {
		t.Parallel()
		fx := newE3bFixture(t, "000000608", "Uma", "Union")
		c := e3bOpenCase(t, fx, "unrecorded")
		_, err := fx.s.svc.ApproveSuspensionCase(t.Context(), e3bFinalChecker, "req-e3b-unrecorded",
			c.Reference, SuspensionCaseDecisionRequest{})
		var blocked *SuspensionBlockedError
		if !errors.As(err, &blocked) {
			t.Fatalf("approval with unrecorded checks = %v, want SuspensionBlockedError", err)
		}
		if got := e3bRegistrationState(t, fx, fx.vat.Reference); got != TypeRegistrationStateActive {
			t.Fatalf("tax type state = %q, want active", got)
		}
	})
	t.Run("failing open cases check", func(t *testing.T) {
		t.Parallel()
		fx := newE3bFixture(t, "000000609", "Vito", "Vine")
		fx.open.SeedOpenCase(OpenCase{Reference: "audit-open-1", TaxType: "vat", Kind: "audit", State: "open"})
		c := e3bOpenCase(t, fx, "open audit case")
		evaluated := e3bEvaluate(t, fx, c.Reference)
		check := e3bFindCheck(t, evaluated.Checks, SuspensionCheckOpenCases)
		if check.Outcome != SuspensionCheckFailed {
			t.Fatalf("open cases outcome = %q, want failed", check.Outcome)
		}
		_, err := fx.s.svc.ApproveSuspensionCase(t.Context(), e3bFinalChecker, "req-e3b-failing",
			c.Reference, SuspensionCaseDecisionRequest{})
		var blocked *SuspensionBlockedError
		if !errors.As(err, &blocked) {
			t.Fatalf("approval with failing check = %v, want SuspensionBlockedError", err)
		}
		if got := e3bRegistrationState(t, fx, fx.vat.Reference); got != TypeRegistrationStateActive {
			t.Fatalf("tax type state = %q, want active", got)
		}
	})
	t.Run("stale check records", func(t *testing.T) {
		t.Parallel()
		fx := newE3bFixture(t, "000000610", "Wade", "Whiskey")
		c := e3bOpenCase(t, fx, "stale")
		e3bEvaluate(t, fx, c.Reference)
		execR7bSQL(t, fx.s,
			`UPDATE suspension_check SET evaluated_at = evaluated_at - interval '2 days' WHERE case_ref = $1`,
			c.Reference)
		_, err := fx.s.svc.ApproveSuspensionCase(t.Context(), e3bFinalChecker, "req-e3b-stale",
			c.Reference, SuspensionCaseDecisionRequest{})
		var stale *SuspensionCheckStaleError
		if !errors.As(err, &stale) {
			t.Fatalf("approval with stale checks = %v, want SuspensionCheckStaleError", err)
		}
		if got := e3bRegistrationState(t, fx, fx.vat.Reference); got != TypeRegistrationStateActive {
			t.Fatalf("tax type state = %q, want active", got)
		}
	})
}

func TestE3bPendingCaseLocksMaintenanceAndTransferAllowsCorrectionsAndPayments(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000611", "Xena", "Xray")
	c := e3bOpenCase(t, fx, "locking")

	e3bAssertOperationsLocked(t, fx, c, []TaxTypeOperation{TaxTypeOperationMaintenance, TaxTypeOperationTransfer})
	e3bAssertOperationsAllowed(t, fx, []TaxTypeOperation{TaxTypeOperationCorrection, TaxTypeOperationPayment}, "while pending")
	if err := fx.s.svc.AuthorizeTaxTypeOperation(t.Context(), fx.vat.Reference, TaxTypeOperation("unknown")); api.Status(err) != 422 {
		t.Fatalf("unknown operation error = %v (status %d), want 422", err, api.Status(err))
	}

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

	// Database layer: direct configuration and transfer updates are refused.
	e3bAssertSuspensionLockViolation(t, fx,
		`UPDATE type_registration SET state = 'closed' WHERE reference = $1`,
		"direct maintenance update error = %v, want suspension lock violation")
	e3bAssertSuspensionLockViolation(t, fx,
		`UPDATE type_registration SET taxpayer = taxpayer WHERE reference = $1`,
		"direct transfer update error = %v, want suspension lock violation")

	// Rejecting the case closes it and releases both layers.
	rejected, err := fx.s.svc.RejectSuspensionCase(t.Context(), e3bFinalChecker, "req-e3b-lock-reject",
		c.Reference, SuspensionCaseDecisionRequest{Reason: e3bStringPtr("withdrawn maintenance")})
	if err != nil {
		t.Fatalf("reject suspension case: %v", err)
	}
	if rejected.State != SuspensionCaseStateRejected || rejected.ClosedAt == nil {
		t.Fatalf("rejected case = %+v", rejected)
	}
	e3bAssertOperationsAllowed(t, fx, []TaxTypeOperation{
		TaxTypeOperationMaintenance, TaxTypeOperationTransfer,
		TaxTypeOperationCorrection, TaxTypeOperationPayment,
	}, "after rejection")
	e3bAssertDirectUpdateAllowed(t, fx, `UPDATE type_registration SET updated_at = updated_at WHERE reference = $1`,
		"maintenance update after rejection = %v, want nil")
	e3bAssertDirectUpdateAllowed(t, fx, `UPDATE type_registration SET taxpayer = taxpayer WHERE reference = $1`,
		"transfer update after rejection = %v, want nil")
}

func e3bAssertOperationsLocked(t *testing.T, fx *e3bFixture, c SuspensionCase, operations []TaxTypeOperation) {
	t.Helper()
	for _, operation := range operations {
		err := fx.s.svc.AuthorizeTaxTypeOperation(t.Context(), fx.vat.Reference, operation)
		var locked *SuspensionLockedError
		if !errors.As(err, &locked) {
			t.Fatalf("%s operation error = %v, want SuspensionLockedError", operation, err)
		}
		if locked.CaseReference != c.Reference || locked.TaxType != "vat" || locked.Operation != operation {
			t.Fatalf("lock error = %+v", locked)
		}
		if api.Status(err) != 409 {
			t.Fatalf("%s operation status = %d, want 409", operation, api.Status(err))
		}
	}
}

func e3bAssertOperationsAllowed(t *testing.T, fx *e3bFixture, operations []TaxTypeOperation, phase string) {
	t.Helper()
	for _, operation := range operations {
		if err := fx.s.svc.AuthorizeTaxTypeOperation(t.Context(), fx.vat.Reference, operation); err != nil {
			t.Fatalf("%s operation %s = %v, want nil", operation, phase, err)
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
		fx.balances.SeedBalance(TaxTypeBalance{TaxType: "vat", Amount: "25.00", Kind: BalanceKindCredit})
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
		fx.balances.SeedBalance(TaxTypeBalance{
			TaxType: "vat", Amount: "10.00", Kind: BalanceKindDebit,
			Unpaid: true, PaymentNoticeDate: notice,
		})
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
		if got := scalarInt(t, fx.s.store,
			`SELECT count(*) FROM filing_instruction WHERE case_ref = $1`, c.Reference); got != 1 {
			t.Fatalf("filing instructions after retry = %d, want 1", got)
		}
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
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM filing_instruction WHERE case_ref = $1`, c.Reference); got != wantFilingInstructions {
		t.Fatalf("filing instructions after rollback = %d, want %d", got, wantFilingInstructions)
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
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM filing_instruction WHERE case_ref = $1`, c.Reference); got != 1 {
		t.Fatalf("filing pause instructions = %d, want 1", got)
	}
	if got := e3bOutboxCount(t, fx, outbox.ActionSuspensionExecuted); got != 1 {
		t.Fatalf("owner notices = %d, want 1", got)
	}
	if got := e3bRegistrationState(t, fx, fx.vat.Reference); got != TypeRegistrationStateSuspended {
		t.Fatalf("tax type state = %q, want suspended", got)
	}
}

func TestE3bCloseWithoutSuspension(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		state  string
		action func(*Service, context.Context, auth.Principal, string, string) (SuspensionCase, error)
	}{
		{name: "reject", state: SuspensionCaseStateRejected, action: func(svc *Service, ctx context.Context, actor auth.Principal, requestID, ref string) (SuspensionCase, error) {
			return svc.RejectSuspensionCase(ctx, actor, requestID, ref,
				SuspensionCaseDecisionRequest{Reason: e3bStringPtr("not required")})
		}},
		{name: "withdraw", state: SuspensionCaseStateWithdrawn, action: func(svc *Service, ctx context.Context, actor auth.Principal, requestID, ref string) (SuspensionCase, error) {
			return svc.WithdrawSuspensionCase(ctx, actor, requestID, ref,
				SuspensionCaseDecisionRequest{Reason: e3bStringPtr("owner withdrew")})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fx := newE3bFixture(t, "000000617", "Dina", "Delta")
			c := e3bOpenCase(t, fx, "close without suspension")
			closed, err := tc.action(fx.s.svc, t.Context(), e3bFinalChecker, "req-e3b-"+tc.name, c.Reference)
			if err != nil {
				t.Fatalf("%s suspension case: %v", tc.name, err)
			}
			if closed.State != tc.state || closed.ClosedAt == nil {
				t.Fatalf("closed case = %+v", closed)
			}
			e3bAssertNoSuspensionEffects(t, fx, tc.name, c.Reference)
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
	if got := scalarInt(t, fx.s.store, `SELECT count(*) FROM filing_instruction`); got != 0 {
		t.Fatalf("filing instructions = %d, want 0", got)
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
		fx.vat.Reference, ActionTypeRegistrationSuspended); got != 0 {
		t.Fatalf("suspension history rows = %d, want 0", got)
	}
	if len(fx.filing.PauseInstructions()) != 0 {
		t.Fatalf("filing adapter pauses = %+v, want none", fx.filing.PauseInstructions())
	}
	_, err := fx.s.svc.ApproveSuspensionCase(t.Context(), e3bFinalChecker, "req-e3b-after-close",
		caseRef, SuspensionCaseDecisionRequest{})
	var caseClosed *SuspensionCaseClosedError
	if !errors.As(err, &caseClosed) {
		t.Fatalf("approval after %s = %v, want SuspensionCaseClosedError", name, err)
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

	// Validation and authority refusals.
	e3bAssertOpenValidationAndAuthority(t, fx)

	// Evaluating requires an authorized checker or service actor.
	e3bAssertEvaluationAuthorityErrors(t, fx, c)

	// Missing references report typed not-found errors.
	e3bAssertMissingCaseErrors(t, fx)

	// Close decisions require a reason and matching revision.
	e3bAssertCloseDecisionErrors(t, fx, c)

	// Approve with stale revision and closed case after withdrawal.
	e3bAssertApproveStaleAndClosedCase(t, fx, c)
}

func e3bAssertZeroServiceErrors(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	var zero Service
	if _, err := zero.OpenSuspensionCase(ctx, e3bSupervisor, "req", "tin", "ref", SuspensionCaseRequest{}); err == nil {
		t.Fatal("zero service open = nil error, want error")
	}
	if _, err := zero.EvaluateSuspensionCaseChecks(ctx, e3bSupervisor, "req", "ref"); err == nil {
		t.Fatal("zero service evaluate = nil error, want error")
	}
	if _, err := zero.ApproveSuspensionCase(ctx, e3bFinalChecker, "req", "ref", SuspensionCaseDecisionRequest{}); err == nil {
		t.Fatal("zero service approve = nil error, want error")
	}
	if _, err := zero.RejectSuspensionCase(ctx, e3bFinalChecker, "req", "ref", SuspensionCaseDecisionRequest{}); err == nil {
		t.Fatal("zero service reject = nil error, want error")
	}
	if _, err := zero.GetSuspensionCase(ctx, "ref"); err == nil {
		t.Fatal("zero service get = nil error, want error")
	}
	if err := zero.AuthorizeTaxTypeOperation(ctx, "vat", TaxTypeOperationMaintenance); err == nil {
		t.Fatal("zero service lock guard = nil error, want error")
	}
	if err := zero.AuthorizeTaxTypeOperation(ctx, "vat", TaxTypeOperationCorrection); err != nil {
		t.Fatalf("zero service correction guard = %v, want nil", err)
	}
}

func e3bAssertOpenValidationAndAuthority(t *testing.T, fx *e3bFixture) {
	t.Helper()
	ctx := t.Context()
	var validation *party.ValidationError
	if _, err := fx.s.svc.OpenSuspensionCase(ctx, e3bSupervisor, "req-invalid",
		fx.app.Taxpayer.TIN, fx.vat.Reference, SuspensionCaseRequest{}); !errors.As(err, &validation) {
		t.Fatalf("open without reason = %v, want validation error", err)
	}
	if _, err := fx.s.svc.OpenSuspensionCase(ctx, e3bSupervisor, "req-stale",
		fx.app.Taxpayer.TIN, fx.vat.Reference, SuspensionCaseRequest{
			Revision: e3bIntPtr(99), Reason: e3bStringPtr("stale"),
		}); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("open with stale revision = %v, want ErrStaleRevision", err)
	}
	if _, err := fx.s.svc.OpenSuspensionCase(ctx, e3bMaker, "req-forbidden",
		fx.app.Taxpayer.TIN, fx.vat.Reference, SuspensionCaseRequest{Reason: e3bStringPtr("maker")}); api.Status(err) != 403 {
		t.Fatalf("maker open = %v, want forbidden", err)
	}
	badOffice, otherOffice := e3bOfficeMismatchPrincipals()
	if _, err := fx.s.svc.OpenSuspensionCase(ctx, badOffice, "req-bad-office",
		fx.app.Taxpayer.TIN, fx.vat.Reference, SuspensionCaseRequest{Reason: e3bStringPtr("office")}); api.Status(err) != 403 {
		t.Fatalf("bad-office open = %v, want forbidden", err)
	}
	if _, err := fx.s.svc.OpenSuspensionCase(ctx, otherOffice, "req-other-office",
		fx.app.Taxpayer.TIN, fx.vat.Reference, SuspensionCaseRequest{Reason: e3bStringPtr("office")}); api.Status(err) != 404 {
		t.Fatalf("other-office open = %v, want not found", err)
	}
}

func e3bOfficeMismatchPrincipals() (auth.Principal, auth.Principal) {
	badOffice := auth.Principal{
		ID: e3bSupervisor.ID, Roles: []auth.Role{auth.RoleChecker},
		Office: auth.Office("C"), Offices: []auth.Office{"A"},
	}
	otherOffice := auth.Principal{
		ID: e3bSupervisor.ID, Roles: []auth.Role{auth.RoleChecker},
		Office: auth.Office("B"), Offices: []auth.Office{"B"},
	}
	return badOffice, otherOffice
}

func e3bAssertEvaluationAuthorityErrors(t *testing.T, fx *e3bFixture, c SuspensionCase) {
	t.Helper()
	ctx := t.Context()
	badOffice, otherOffice := e3bOfficeMismatchPrincipals()
	if _, err := fx.s.svc.EvaluateSuspensionCaseChecks(ctx, e3bMaker, "req-eval-maker", c.Reference); api.Status(err) != 403 {
		t.Fatalf("maker evaluation = %v, want forbidden", err)
	}
	if _, err := fx.s.svc.EvaluateSuspensionCaseChecks(ctx, badOffice, "req-eval-office", c.Reference); api.Status(err) != 403 {
		t.Fatalf("bad-office evaluation = %v, want forbidden", err)
	}
	if _, err := fx.s.svc.EvaluateSuspensionCaseChecks(ctx, otherOffice, "req-eval-office", c.Reference); api.Status(err) != 404 {
		t.Fatalf("other-office evaluation = %v, want not found", err)
	}
}

func e3bAssertMissingCaseErrors(t *testing.T, fx *e3bFixture) {
	t.Helper()
	ctx := t.Context()
	if _, err := fx.s.svc.GetSuspensionCase(ctx, "missing"); !errors.Is(err, ErrSuspensionCaseNotFound) {
		t.Fatalf("get missing = %v, want not found", err)
	}
	if _, err := fx.s.svc.EvaluateSuspensionCaseChecks(ctx, e3bFinalChecker, "req", "missing"); !errors.Is(err, ErrSuspensionCaseNotFound) {
		t.Fatalf("evaluate missing = %v, want not found", err)
	}
	if _, err := fx.s.svc.ApproveSuspensionCase(ctx, e3bFinalChecker, "req", "missing", SuspensionCaseDecisionRequest{}); !errors.Is(err, ErrSuspensionCaseNotFound) {
		t.Fatalf("approve missing = %v, want not found", err)
	}
	if _, err := fx.s.svc.RejectSuspensionCase(ctx, e3bFinalChecker, "req", "missing", SuspensionCaseDecisionRequest{Reason: e3bStringPtr("r")}); !errors.Is(err, ErrSuspensionCaseNotFound) {
		t.Fatalf("reject missing = %v, want not found", err)
	}
}

func e3bAssertCloseDecisionErrors(t *testing.T, fx *e3bFixture, c SuspensionCase) {
	t.Helper()
	ctx := t.Context()
	var validation *party.ValidationError
	if _, err := fx.s.svc.RejectSuspensionCase(ctx, e3bFinalChecker, "req", c.Reference, SuspensionCaseDecisionRequest{}); !errors.As(err, &validation) {
		t.Fatalf("reject without reason = %v, want validation error", err)
	}
	if _, err := fx.s.svc.RejectSuspensionCase(ctx, e3bFinalChecker, "req", c.Reference,
		SuspensionCaseDecisionRequest{Revision: e3bIntPtr(9), Reason: e3bStringPtr("r")}); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("reject stale revision = %v, want ErrStaleRevision", err)
	}
	if _, err := fx.s.svc.RejectSuspensionCase(ctx, e3bMaker, "req", c.Reference,
		SuspensionCaseDecisionRequest{Reason: e3bStringPtr("r")}); api.Status(err) != 403 {
		t.Fatalf("maker reject = %v, want forbidden", err)
	}
}

func e3bAssertApproveStaleAndClosedCase(t *testing.T, fx *e3bFixture, c SuspensionCase) {
	t.Helper()
	ctx := t.Context()
	e3bEvaluate(t, fx, c.Reference)
	if _, err := fx.s.svc.ApproveSuspensionCase(ctx, e3bFinalChecker, "req-app-stale", c.Reference,
		SuspensionCaseDecisionRequest{Revision: e3bIntPtr(99)}); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("approve stale revision = %v, want ErrStaleRevision", err)
	}
	withdrawn, err := fx.s.svc.WithdrawSuspensionCase(ctx, e3bFinalChecker, "req-withdraw", c.Reference,
		SuspensionCaseDecisionRequest{Reason: e3bStringPtr("withdraw")})
	if err != nil || withdrawn.State != SuspensionCaseStateWithdrawn {
		t.Fatalf("withdraw case = %+v, %v", withdrawn, err)
	}
	if _, err := fx.s.svc.EvaluateSuspensionCaseChecks(ctx, e3bFinalChecker, "req-closed", c.Reference); !errors.Is(err, ErrSuspensionCaseClosed) {
		t.Fatalf("evaluate closed case = %v, want closed error", err)
	}
	if _, err := fx.s.svc.WithdrawSuspensionCase(ctx, e3bFinalChecker, "req-again", c.Reference,
		SuspensionCaseDecisionRequest{Reason: e3bStringPtr("again")}); !errors.Is(err, ErrSuspensionCaseClosed) {
		t.Fatalf("withdraw closed case = %v, want closed error", err)
	}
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
	balanceAdapter := NewLocalBalanceAdapter()
	if _, err := balanceAdapter.Balance(ctx, BalanceQuery{}); err == nil {
		t.Fatal("empty query passed")
	}
	q := BalanceQuery{Registration: "vat-1", TaxType: "vat", Currency: "ABC", Cutoff: fixedInstant, FractionalDigits: 2}
	if _, err := balanceAdapter.Balance(ctx, q); !errors.Is(err, errMissingBalance) {
		t.Fatalf("missing balance = %v", err)
	}
	balanceAdapter.SeedBalance(zeroEvidence(q))
	balanceAdapter.ClearBalance(q.Registration, q.Currency)
	if _, err := balanceAdapter.Balance(ctx, q); !errors.Is(err, errMissingBalance) {
		t.Fatalf("cleared balance = %v", err)
	}
}

func e3bAssertFilingAdapterEdges(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	filingAdapter := NewLocalSuspensionFilingAdapter()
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
	if _, err := fx.s.svc.GetSuspensionCase(ctx, c.Reference); err == nil {
		t.Fatal("GetSuspensionCase on closed store = nil error, want error")
	}
	if err := fx.s.svc.AuthorizeTaxTypeOperation(ctx, c.Registration, TaxTypeOperationTransfer); err == nil {
		t.Fatal("AuthorizeTaxTypeOperation on closed store = nil error, want error")
	}
}

func TestE3bSuspensionOpenRequiresActiveTypeAndHandlesRevision(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000620", "Gina", "Golf")
	today := fixedInstant.Format("2006-01-02")
	batch := createLaterTypeBatch(t, fx.s, tokenOwner, fx.app.Taxpayer.TIN,
		map[string]any{"type": "paye", "requested_start": today})
	pending := batch.Registrations[0]
	if pending.State != TypeRegistrationStatePending {
		t.Fatalf("pending type = %+v", pending)
	}
	_, err := fx.s.svc.OpenSuspensionCase(t.Context(), e3bSupervisor, "req-pending-type",
		fx.app.Taxpayer.TIN, pending.Reference, SuspensionCaseRequest{Reason: e3bStringPtr("not active")})
	if api.Status(err) != 409 {
		t.Fatalf("open on pending type = %v, want 409", err)
	}
	// A matching revision is accepted.
	c, err := fx.s.svc.OpenSuspensionCase(t.Context(), e3bSupervisor, "req-active-type",
		fx.app.Taxpayer.TIN, fx.vat.Reference, SuspensionCaseRequest{
			Revision: e3bIntPtr(fx.vat.Revision), Reason: e3bStringPtr("active type"),
		})
	if err != nil {
		t.Fatalf("open active type with matching revision: %v", err)
	}
	if c.TaxType != "vat" {
		t.Fatalf("case tax type = %q", c.TaxType)
	}
}
