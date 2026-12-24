package registration

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"
)

// E16h runs through the routes production uses. The simulated Accounting
// module posts dated snapshots, a maker proposes closure and a checker
// approves it, and a checker records suspension gates and approves the case.
// A snapshot counts only when its cutoff falls on the evaluation day and is
// not after the evaluation instant.

func e16hCutoff(at time.Time) string { return at.In(time.UTC).Format(time.RFC3339Nano) }

func e16hSnapshotCount(t *testing.T, s *testServer, registration string) int64 {
	t.Helper()
	return scalarInt(t, s.store, `SELECT count(*) FROM registration_balance_snapshot WHERE registration = $1`, registration)
}

// e16hBlocking returns the gate reasons a refused approval reports.
func e16hBlocking(t *testing.T, rec *httptest.ResponseRecorder) []string {
	t.Helper()
	var out []string
	for _, issue := range decodeProblem(t, rec).Errors {
		if issue.Reason == reasonClearanceBlocked {
			out = append(out, issue.Detail)
		}
	}
	return out
}

func e16hClosureApprove(t *testing.T, fx *e4cFixture, request string) *httptest.ResponseRecorder {
	t.Helper()
	return fx.s.request(t, tokenCheckerA, http.MethodPost,
		taxpayerStatusRequestsPath(fx.app.Taxpayer.TIN)+"/"+request+"/approve",
		mustJSON(t, map[string]any{"reason": "closure review"}), "")
}

// e16hDailyRun runs the daily recheck through the service route, as the
// scheduler does, which re-evaluates pending closure clearances.
func e16hDailyRun(t *testing.T, s *testServer, day, key string) {
	t.Helper()
	assertStatus(t, s.request(t, tokenService, http.MethodPost, "/api/v1/due-work",
		mustJSON(t, map[string]any{"date": day}), key), http.StatusOK)
}

func e16hClosureGate(t *testing.T, s *testServer, request string) string {
	t.Helper()
	return scalarString(t, s.store,
		`SELECT outcome || ':' || reason FROM deregistration_clearance_gate WHERE case_ref = $1 AND gate_kind = 'balances'`, request)
}

// e16hPendingSuspension opens a suspension case through the maker proposal
// and checker approval routes, with no balance evidence posted.
func e16hPendingSuspension(t *testing.T, s *testServer, number, given, family string) (string, string) {
	t.Helper()
	app := approveBusiness(t, s, number, given, family, "500000.00", []any{})
	vat := activateTypes(t, s, app.Taxpayer.TIN, fixedInstant.Format(isoDateLayout), "vat")["vat"]
	req := e3fProposeSuspension(t, s, tokenMakerA, app.Taxpayer.TIN, vat.Reference)
	first, _, _ := e3fDecisionPaths(app.Taxpayer.TIN, vat.Reference, req.Reference)
	return vat.Reference, requireSuspensionCaseReference(t, e3fApproveStatus(t, s, first))
}

func e16hRecordGate(t *testing.T, s *testServer, caseRef, kind string) SuspensionCheck {
	t.Helper()
	rec := s.request(t, tokenCheckerFields, http.MethodPost,
		"/api/v1/suspension-cases/"+caseRef+"/checks/"+kind, `{"outcome":"passed"}`, "")
	assertStatus(t, rec, http.StatusOK)
	var c SuspensionCase
	if err := json.Unmarshal(rec.Body.Bytes(), &c); err != nil {
		t.Fatalf("decode suspension case: %v", err)
	}
	return e3bFindCheck(t, c.Checks, kind)
}

func e16hSuspensionGate(t *testing.T, s *testServer, caseRef string) string {
	t.Helper()
	return scalarString(t, s.store,
		`SELECT outcome || ':' || COALESCE(detail->>'reason', '') FROM suspension_check WHERE case_ref = $1 AND check_kind = 'balances'`, caseRef)
}

func e16hSuspensionApprove(t *testing.T, s *testServer, caseRef string) *httptest.ResponseRecorder {
	t.Helper()
	return s.request(t, tokenCheckerFields, http.MethodPost, "/api/v1/suspension-cases/"+caseRef+"/approve",
		e3fReasonBody(t, "clearance gates passed"), "")
}

// Closure journey: it starts with no evidence and is refused with a visible
// reason for missing, previous-day and future-dated evidence. Each post is
// picked up by the daily recheck route, and approval completes once
// Accounting posts today's confirmed zero.
func TestE16hClosureWaitsForDatedBalanceEvidence(t *testing.T) {
	t.Parallel()
	fx := newE4cFixtureWithoutBalance(t, "000000951", "Una", "Umber")
	now := fx.clock.Now()
	req := e4cProposeDeregistration(t, fx, "CESS-E16H")
	requireEqual(t, "gate after proposal", e16hClosureGate(t, fx.s, req.Reference), SuspensionCheckFailed+":"+balanceUnavailable)

	steps := []struct {
		name            string
		post            *BalanceSnapshotRequest
		status          int
		outcome, reason string
		snapshots       int64
	}{
		{"no evidence", nil, http.StatusConflict, SuspensionCheckFailed, balanceUnavailable, 0},
		{"previous day", &BalanceSnapshotRequest{Cutoff: e16hCutoff(now.AddDate(0, 0, -1))}, http.StatusConflict, SuspensionCheckFailed, balanceStale, 1},
		{"future cutoff", &BalanceSnapshotRequest{Cutoff: e16hCutoff(now.Add(time.Minute))}, http.StatusConflict, SuspensionCheckFailed, balanceStale, 2},
		{"confirmed zero today", &BalanceSnapshotRequest{}, http.StatusOK, SuspensionCheckPassed, DeregistrationReasonZeroBalance, 3},
	}
	for _, step := range steps {
		t.Logf("closure approval with %s", step.name)
		if step.post != nil {
			seedBalance(t, fx.s, fx.vat.Reference, *step.post)
		}
		e16hDailyRun(t, fx.s, now.Format(isoDateLayout), "e16h-daily-"+step.name)
		rec := e16hClosureApprove(t, fx, req.Reference)
		assertStatus(t, rec, step.status)
		if step.status == http.StatusConflict {
			requireTrue(t, "refusal names the balance gate reason",
				slices.Contains(e16hBlocking(t, rec), SuspensionCheckBalances+":"+step.reason))
		}
		requireEqual(t, "stored balance gate", e16hClosureGate(t, fx.s, req.Reference), step.outcome+":"+step.reason)
		requireEqual(t, "posted snapshots", e16hSnapshotCount(t, fx.s, fx.vat.Reference), step.snapshots)
	}
	requireEqual(t, "taxpayer status", scalarString(t, fx.s.store, `SELECT status FROM taxpayer WHERE tin = $1`, fx.app.Taxpayer.TIN), TaxpayerStatusDeregistered)
	requireEqual(t, "request decision", scalarString(t, fx.s.store,
		`SELECT decision_state FROM taxpayer_status_request WHERE reference = $1`, req.Reference), TypeStatusRequestApproved)
	requireEqual(t, "refusal audit rows", scalarInt(t, fx.s.store,
		`SELECT count(*) FROM audit_record WHERE action = 'refusal' AND reason = 'deregistration clearance blocked'`), int64(3))
	requireEqual(t, "snapshot audit rows", scalarInt(t, fx.s.store,
		`SELECT count(*) FROM audit_record WHERE action = $1 AND target = $2`, actionBalanceSnapshotRecorded, fx.vat.Reference), int64(3))
}

// Registrations of the same type: only the one with a confirmed zero at the
// required cutoff passes its gate. Missing, previous-day and future-dated
// evidence each block with a visible reason. The suspension journey then
// starts from the registration with no evidence: Accounting posts today's
// zero, the gate passes and approval executes. Approval rechecks, so evidence
// superseded after a gate passed blocks the final decision until it is fresh.
func TestE16hOnlyConfirmedRegistrationPasses(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	rows := []struct {
		name, number    string
		given, family   string
		post            *BalanceSnapshotRequest
		outcome, reason string
	}{
		{"confirmed zero today", "000000951", "Una", "Umber", &BalanceSnapshotRequest{}, SuspensionCheckPassed, ""},
		{"no evidence", "000000952", "Vic", "Vale", nil, SuspensionCheckFailed, balanceUnavailable},
		{"previous day", "000000953", "Wes", "Wade", &BalanceSnapshotRequest{Cutoff: e16hCutoff(fixedInstant.AddDate(0, 0, -1))}, SuspensionCheckFailed, balanceStale},
		{"future cutoff", "000000954", "Xia", "Xu", &BalanceSnapshotRequest{Cutoff: e16hCutoff(fixedInstant.Add(time.Minute))}, SuspensionCheckFailed, balanceStale},
	}
	registrations, cases := map[string]string{}, map[string]string{}
	for _, row := range rows {
		registrations[row.name], cases[row.name] = e16hPendingSuspension(t, s, row.number, row.given, row.family)
		if row.post != nil {
			seedBalance(t, s, registrations[row.name], *row.post)
		}
	}
	for _, row := range rows {
		t.Logf("balance gate with %s", row.name)
		caseRef := cases[row.name]
		e16hRecordGate(t, s, caseRef, SuspensionCheckOpenCases)
		e16hRecordGate(t, s, caseRef, SuspensionCheckUnpostedReturns)
		check := e16hRecordGate(t, s, caseRef, SuspensionCheckBalances)
		requireEqual(t, "gate outcome", check.Outcome, row.outcome)
		requireEqual(t, "stored gate", e16hSuspensionGate(t, s, caseRef), row.outcome+":"+row.reason)
		read := s.request(t, tokenCheckerFields, http.MethodGet, "/api/v1/suspension-cases/"+caseRef, "", "")
		assertStatus(t, read, http.StatusOK)
		view := decodeSuspensionCaseCheck(t, read)
		requireEqual(t, "suspension permitted", view.SuspensionPermitted, row.outcome == SuspensionCheckPassed)
		for _, gate := range view.Gates {
			if gate.Kind != SuspensionCheckBalances {
				continue
			}
			if row.reason != "" {
				requireEqual(t, "visible gate reason", gate.Detail[balanceReasonField], any(row.reason))
			} else {
				requireEqual(t, "confirmed amount", gate.Detail["amount"], any("0.00"))
			}
		}
	}

	missing, missingCase := registrations["no evidence"], cases["no evidence"]
	blocked := e16hSuspensionApprove(t, s, missingCase)
	assertStatus(t, blocked, http.StatusConflict)
	requireTrue(t, "refusal names the balance gate", slices.Contains(e16hBlocking(t, blocked), SuspensionCheckBalances+":"+SuspensionCheckFailed))
	seedBalance(t, s, missing, zeroBalance())
	requireEqual(t, "gate after evidence", e16hRecordGate(t, s, missingCase, SuspensionCheckBalances).Outcome, SuspensionCheckPassed)
	assertStatus(t, e16hSuspensionApprove(t, s, missingCase), http.StatusOK)
	requireEqual(t, "registration after approval", scalarString(t, s.store, `SELECT state FROM type_registration WHERE reference = $1`, missing), TypeRegistrationStateSuspended)
	requireEqual(t, "case after approval", scalarString(t, s.store, `SELECT state FROM suspension_case WHERE reference = $1`, missingCase), SuspensionCaseStateExecuted)

	confirmed, confirmedCase := registrations["confirmed zero today"], cases["confirmed zero today"]
	seedBalance(t, s, confirmed, BalanceSnapshotRequest{Cutoff: e16hCutoff(fixedInstant.AddDate(0, 0, -1))})
	blocked = e16hSuspensionApprove(t, s, confirmedCase)
	assertStatus(t, blocked, http.StatusConflict)
	requireTrue(t, "superseded evidence blocks approval", slices.Contains(e16hBlocking(t, blocked), SuspensionCheckBalances+":"+SuspensionCheckFailed))
	requireEqual(t, "registration while blocked", scalarString(t, s.store, `SELECT state FROM type_registration WHERE reference = $1`, confirmed), TypeRegistrationStateActive)
	seedBalance(t, s, confirmed, zeroBalance())
	assertStatus(t, e16hSuspensionApprove(t, s, confirmedCase), http.StatusOK)
	requireEqual(t, "confirmed registration after approval", scalarString(t, s.store, `SELECT state FROM type_registration WHERE reference = $1`, confirmed), TypeRegistrationStateSuspended)
	for _, row := range rows[2:] {
		requireEqual(t, row.name+" registration untouched", scalarString(t, s.store,
			`SELECT state FROM type_registration WHERE reference = $1`, registrations[row.name]), TypeRegistrationStateActive)
	}
}

// Credit of 100 with 30 reserved reads as 70 available, and the reservation
// stays visible in the stored snapshot and the suspension gate.
func TestE16hCreditReservationRemainsVisible(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	vat, caseRef := e16hPendingSuspension(t, s, "000000953", "Wes", "Wade")
	got := seedBalance(t, s, vat, BalanceSnapshotRequest{Credit: "100", ReservedCredit: "30", ActivePlan: "plan-1"})
	requireEqual(t, "posted snapshot", got.Kind+" "+got.Amount+" reserved "+got.ReservedCredit+" available "+got.AvailableCredit+" "+got.ActivePlan,
		BalanceKindCredit+" 100.00 reserved 30.00 available 70.00 plan-1")
	requireEqual(t, "stored components", scalarString(t, s.store,
		`SELECT debit_minor || ':' || credit_minor || ':' || reserved_credit_minor || ':' || active_plan
		 FROM registration_balance_snapshot WHERE source_revision = $1`, got.SourceRevision), "0:10000:3000:plan-1")

	check := e16hRecordGate(t, s, caseRef, SuspensionCheckBalances)
	for field, want := range map[string]string{
		"amount": "100.00", "reserved_credit": "30.00", "available_credit": "70.00", "active_plan": "plan-1", fieldKind: BalanceKindCredit,
	} {
		requireEqual(t, "gate "+field, check.Detail[field], any(want))
		requireEqual(t, "stored gate "+field, scalarString(t, s.store,
			`SELECT detail->>$2 FROM suspension_check WHERE case_ref = $1 AND check_kind = 'balances'`, caseRef, field), want)
	}
}

// Unreadable evidence never becomes evidence: each inconsistent post is
// refused with a field reason, stores nothing and leaves an audit refusal, so
// the gate stays unavailable. A replayed revision is idempotent and a changed
// replay conflicts.
func TestE16hRejectInconsistentEvidence(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	vat, caseRef := e16hPendingSuspension(t, s, "000000954", "Xia", "Xu")
	base := func() map[string]any {
		return map[string]any{
			"currency": s.pack.Currency, "cutoff": e16hCutoff(fixedInstant), "source_revision": "rev-bad",
			"debit": "0", "credit": "0", "reserved_credit": "0",
		}
	}
	cases := []struct {
		name, field    string
		value          any
		pointer, issue string
	}{
		{"missing currency", "currency", "", "/currency", reasonMissing},
		{"other currency", "currency", "XYZ", "/currency", reasonMismatch},
		{"missing cutoff", "cutoff", "", "/cutoff", reasonMissing},
		{"unreadable cutoff", "cutoff", "yesterday", "/cutoff", reasonInvalidValue},
		{"blank revision", "source_revision", " ", "/source_revision", reasonMissing},
		{"missing debit", "debit", "", "/debit", reasonMissing},
		{"scale", "debit", "1.001", "/debit", reasonInvalidValue},
		{"negative", "credit", "-1", "/credit", reasonInvalidValue},
		{"reservation", "reserved_credit", "30", "/reserved_credit", reasonExceedsAvailable},
		{"net", "amount", "1", "/amount", reasonMismatch},
		{"side", "kind", BalanceKindCredit, "/kind", reasonMismatch},
		{"available", "available_credit", "1", "/available_credit", reasonMismatch},
		{"notice date", "payment_notice_date", "2026-13-01", "/payment_notice_date", reasonInvalidDate},
	}
	for i, tc := range cases {
		t.Logf("refuse %s", tc.name)
		body := base()
		body[tc.field] = tc.value
		rec := s.request(t, tokenService, http.MethodPost, balanceSnapshotPath(vat), mustJSON(t, body), "")
		assertStatus(t, rec, http.StatusUnprocessableEntity)
		issue, ok := findIssue(decodeProblem(t, rec).Errors, tc.pointer)
		requireTrue(t, tc.name+" names "+tc.pointer, ok)
		requireEqual(t, tc.name+" reason", issue.Reason, tc.issue)
		requireEqual(t, "stored snapshots", e16hSnapshotCount(t, s, vat), int64(0))
		requireEqual(t, "audit refusals", scalarInt(t, s.store,
			`SELECT count(*) FROM audit_record WHERE purpose = $1 AND outcome = 'failed'`, actionBalanceSnapshotRecorded), int64(i+1))
	}
	access := []struct {
		name, token, registration string
		status                    int
	}{
		{"checker", tokenCheckerA, vat, http.StatusForbidden},
		{"owner", tokenOwner, vat, http.StatusForbidden},
		{"unknown registration", tokenService, "typereg-unknown", http.StatusNotFound},
	}
	for _, tc := range access {
		t.Logf("refuse %s", tc.name)
		assertStatus(t, s.request(t, tc.token, http.MethodPost, balanceSnapshotPath(tc.registration), mustJSON(t, base()), ""), tc.status)
	}
	requireEqual(t, "gate without readable evidence", e16hRecordGate(t, s, caseRef, SuspensionCheckBalances).Detail[balanceReasonField], any(balanceUnavailable))

	replay := BalanceSnapshotRequest{SourceRevision: "rev-1"}
	first := seedBalance(t, s, vat, replay)
	again := seedBalance(t, s, vat, replay)
	requireEqual(t, "replay returns the stored post", again.ReceivedAt, first.ReceivedAt)
	replay.Debit = "5"
	assertStatus(t, postBalance(t, s, vat, replay), http.StatusConflict)
	requireEqual(t, "stored snapshots after replay", e16hSnapshotCount(t, s, vat), int64(1))
}

// Credit with any reservation blocks closure with a visible reason
// and never dispatches a refund task.
func TestE16hReservedCreditDoesNotDispatchRefund(t *testing.T) {
	t.Parallel()
	fx := newE4cFixtureWithoutBalance(t, "000000955", "Yan", "Yew")
	seedBalance(t, fx.s, fx.vat.Reference, BalanceSnapshotRequest{Credit: "100", ReservedCredit: "30"})
	req := e4cProposeDeregistration(t, fx, "CESS-RESERVED")
	rec := e16hClosureApprove(t, fx, req.Reference)
	assertStatus(t, rec, http.StatusConflict)
	requireTrue(t, "refusal names the reservation", slices.Contains(e16hBlocking(t, rec), SuspensionCheckBalances+":credit_reserved"))
	requireEqual(t, "stored balance gate", e16hClosureGate(t, fx.s, req.Reference), SuspensionCheckFailed+":credit_reserved")
	requireEqual(t, "refund tasks", e4cTaskCount(t, fx, DeregistrationTaskDestinationAccounting, DeregistrationTaskActionRefund), int64(0))
	requireEqual(t, "refund requests", scalarInt(t, fx.s.store, `SELECT count(*) FROM deregistration_refund_request`), int64(0))
}
