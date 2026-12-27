package registration

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

// E16h runs through the routes production uses. The ledger answers the balance
// question, a maker proposes closure and a checker approves it, and a checker
// records suspension gates and approves the case. A balance counts only when
// its cutoff falls on the evaluation day and is not after the evaluation
// instant. The tests seed those answers in a stand-in ledger.

func e16hCutoff(at time.Time) time.Time { return at.In(time.UTC) }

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
// and checker approval routes, with no balance evidence seeded.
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
// reason for missing, previous-day and future-dated evidence. Each answer is
// picked up by the daily recheck route, and approval completes once the
// ledger answers today's confirmed zero.
func TestE16hClosureWaitsForDatedBalanceEvidence(t *testing.T) {
	t.Parallel()
	fx := newE4cFixtureWithoutBalance(t, "000000951", "Una", "Umber")
	now := fx.clock.Now()
	req := e4cProposeDeregistration(t, fx, "CESS-E16H")
	requireEqual(t, "gate after proposal", e16hClosureGate(t, fx.s, req.Reference), SuspensionCheckFailed+":"+balanceUnavailable)

	steps := []struct {
		name            string
		post            *seededBalance
		status          int
		outcome, reason string
	}{
		{"no evidence", nil, http.StatusConflict, SuspensionCheckFailed, balanceUnavailable},
		{"previous day", &seededBalance{Cutoff: e16hCutoff(now.AddDate(0, 0, -1))}, http.StatusConflict, SuspensionCheckFailed, balanceStale},
		{"future cutoff", &seededBalance{Cutoff: e16hCutoff(now.Add(time.Minute))}, http.StatusConflict, SuspensionCheckFailed, balanceStale},
		{"confirmed zero today", &seededBalance{}, http.StatusOK, SuspensionCheckPassed, DeregistrationReasonZeroBalance},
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
	}
	requireEqual(t, "taxpayer status", scalarString(t, fx.s.store, `SELECT status FROM taxpayer WHERE tin = $1`, fx.app.Taxpayer.TIN), TaxpayerStatusDeregistered)
	requireEqual(t, "request decision", scalarString(t, fx.s.store,
		`SELECT decision_state FROM taxpayer_status_request WHERE reference = $1`, req.Reference), TypeStatusRequestApproved)
	requireEqual(t, "refusal audit rows", scalarInt(t, fx.s.store,
		`SELECT count(*) FROM audit_record WHERE action = 'refusal' AND reason = 'deregistration clearance blocked'`), int64(3))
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
		post            *seededBalance
		outcome, reason string
	}{
		{"confirmed zero today", "000000951", "Una", "Umber", &seededBalance{}, SuspensionCheckPassed, ""},
		{"no evidence", "000000952", "Vic", "Vale", nil, SuspensionCheckFailed, balanceUnavailable},
		{"previous day", "000000953", "Wes", "Wade", &seededBalance{Cutoff: e16hCutoff(fixedInstant.AddDate(0, 0, -1))}, SuspensionCheckFailed, balanceStale},
		{"future cutoff", "000000954", "Xia", "Xu", &seededBalance{Cutoff: e16hCutoff(fixedInstant.Add(time.Minute))}, SuspensionCheckFailed, balanceStale},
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
	seedBalance(t, s, confirmed, seededBalance{Cutoff: e16hCutoff(fixedInstant.AddDate(0, 0, -1))})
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
// stays visible in the suspension gate.
func TestE16hCreditReservationRemainsVisible(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	vat, caseRef := e16hPendingSuspension(t, s, "000000953", "Wes", "Wade")
	seedBalance(t, s, vat, seededBalance{Credit: "100", ReservedCredit: "30", ActivePlan: "plan-1"})

	check := e16hRecordGate(t, s, caseRef, SuspensionCheckBalances)
	for field, want := range map[string]string{
		"amount": "100.00", "reserved_credit": "30.00", "available_credit": "70.00", "active_plan": "plan-1", fieldKind: BalanceKindCredit,
	} {
		requireEqual(t, "gate "+field, check.Detail[field], any(want))
		requireEqual(t, "stored gate "+field, scalarString(t, s.store,
			`SELECT detail->>$2 FROM suspension_check WHERE case_ref = $1 AND check_kind = 'balances'`, caseRef, field), want)
	}
}

// Credit with any reservation blocks closure with a visible reason
// and never dispatches a refund task.
func TestE16hReservedCreditDoesNotDispatchRefund(t *testing.T) {
	t.Parallel()
	fx := newE4cFixtureWithoutBalance(t, "000000955", "Yan", "Yew")
	seedBalance(t, fx.s, fx.vat.Reference, seededBalance{Credit: "100", ReservedCredit: "30"})
	req := e4cProposeDeregistration(t, fx, "CESS-RESERVED")
	rec := e16hClosureApprove(t, fx, req.Reference)
	assertStatus(t, rec, http.StatusConflict)
	requireTrue(t, "refusal names the reservation", slices.Contains(e16hBlocking(t, rec), SuspensionCheckBalances+":credit_reserved"))
	requireEqual(t, "stored balance gate", e16hClosureGate(t, fx.s, req.Reference), SuspensionCheckFailed+":credit_reserved")
	requireEqual(t, "refund tasks", e4cTaskCount(t, fx, DeregistrationTaskDestinationAccounting, DeregistrationTaskActionRefund), int64(0))
	requireEqual(t, "refund requests", scalarInt(t, fx.s.store, `SELECT count(*) FROM deregistration_refund_request`), int64(0))
}

type fixedAnswerPort struct {
	answer func(BalanceQuery) TaxTypeBalance
}

func (p fixedAnswerPort) Balance(_ context.Context, q BalanceQuery) (TaxTypeBalance, error) {
	return p.answer(q), nil
}

// A ledger answer that cannot be trusted never becomes evidence: an answer for
// another registration or tax type, without a revision or cutoff, whose
// components cannot be read, whose reservation exceeds the spendable credit or
// whose declared totals disagree with its components reads as incomplete.
func TestE16hInconsistentLedgerAnswerIsIncomplete(t *testing.T) {
	t.Parallel()
	s := &Service{pack: &countrypack.Pack{Currency: "ABC", FractionalDigits: 2}}
	q := s.balanceQuery("reg-1", "vat", time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC))
	good := func(q BalanceQuery) TaxTypeBalance {
		return TaxTypeBalance{
			Registration: q.Registration, TaxType: q.TaxType, Currency: q.Currency, Cutoff: q.Cutoff, SourceRevision: "1",
			Debit: "0.00", Credit: "0.00", ReservedCredit: "0.00", AvailableCredit: "0.00", Amount: "0.00", Kind: BalanceKindNone,
		}
	}
	cases := map[string]func(*TaxTypeBalance){
		"other registration": func(b *TaxTypeBalance) { b.Registration = "reg-2" },
		"other tax type":     func(b *TaxTypeBalance) { b.TaxType = "paye" },
		"other currency":     func(b *TaxTypeBalance) { b.Currency = "XYZ" },
		"no cutoff":          func(b *TaxTypeBalance) { b.Cutoff = time.Time{} },
		"no revision":        func(b *TaxTypeBalance) { b.SourceRevision = " " },
		"unreadable debit":   func(b *TaxTypeBalance) { b.Debit = "abc" },
		"negative credit":    func(b *TaxTypeBalance) { b.Credit = "-1.00" },
		"scale":              func(b *TaxTypeBalance) { b.ReservedCredit = "0.001" },
		"reservation": func(b *TaxTypeBalance) {
			b.Credit, b.Amount, b.Kind, b.AvailableCredit, b.ReservedCredit = "10.00", "10.00", BalanceKindCredit, "10.00", "30.00"
		},
		"net":                func(b *TaxTypeBalance) { b.Amount = "1.00" },
		"side":               func(b *TaxTypeBalance) { b.Kind = BalanceKindCredit },
		"available":          func(b *TaxTypeBalance) { b.AvailableCredit = "1.00" },
		"missing totals":     func(b *TaxTypeBalance) { b.Amount, b.Kind, b.AvailableCredit = "", "", "" },
		"unreadable not due": func(b *TaxTypeBalance) { b.NotYetDue = "abc" },
	}
	for name, spoil := range cases {
		s.balances = fixedAnswerPort{answer: func(q BalanceQuery) TaxTypeBalance {
			b := good(q)
			spoil(&b)
			return b
		}}
		if _, err := s.readBalance(t.Context(), q); !errors.Is(err, ErrBalanceIncomplete) {
			t.Errorf("%s: read balance = %v, want balance_incomplete", name, err)
		}
	}
	s.balances = fixedAnswerPort{answer: good}
	if _, err := s.readBalance(t.Context(), q); err != nil {
		t.Fatalf("consistent answer = %v, want nil", err)
	}
}
