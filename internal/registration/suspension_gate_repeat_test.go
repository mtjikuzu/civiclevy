package registration

import "testing"

// e3bRecordBalancesGate records the balances gate through its route and
// returns the stored check the response carries.
func e3bRecordBalancesGate(t *testing.T, fx *e3bFixture, reference, outcome string) SuspensionCheck {
	t.Helper()
	rec := fx.s.request(t, e3bFinalToken, "POST", e3bCasePath(reference, "checks/"+SuspensionCheckBalances),
		`{"outcome":"`+outcome+`"}`, "")
	assertStatus(t, rec, 200)
	return e3bFindCheck(t, decodeSuspensionCaseForTest(t, rec).Checks, SuspensionCheckBalances)
}

func e3bAssertStoredBalanceCheck(t *testing.T, fx *e3bFixture, reference string, want SuspensionCheck) {
	t.Helper()
	stored := e3bFindCheck(t, e3bStoredCase(t, fx, reference).Checks, SuspensionCheckBalances)
	requireEqual(t, "stored balances outcome", stored.Outcome, want.Outcome)
	requireEqual(t, "stored balances kind", stored.Detail["kind"], want.Detail["kind"])
	requireEqual(t, "stored balances source revision", stored.Detail["source_revision"], want.Detail["source_revision"])
	requireEqual(t, "stored balances route", stored.Detail["route"], want.Detail["route"])
}

// Recording the balances gate again with the outcome it already holds leaves
// the stored check as it was and routes nothing, even though the ledger has
// moved since: the final decision reads the balance afresh before it acts.
func TestSuspensionBalancesGateRepeatKeepsRecordedCheckAndRoutesNothing(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000620", "Kira", "Kilo")
	c := e3bOpenCase(t, fx, "repeat balances gate")
	first := e3bRecordBalancesGate(t, fx, c.Reference, SuspensionCheckPassed)
	requireEqual(t, "first outcome", first.Outcome, SuspensionCheckPassed)
	requireEqual(t, "first kind", first.Detail["kind"], BalanceKindNone)
	tasks := scalarInt(t, fx.s.store, `SELECT count(*) FROM task_notice`)

	seedBalance(t, fx.s, fx.vat.Reference, creditBalance("25.00"))
	second := e3bRecordBalancesGate(t, fx, c.Reference, SuspensionCheckPassed)

	requireEqual(t, "repeat response outcome", second.Outcome, first.Outcome)
	requireEqual(t, "repeat response source revision", second.Detail["source_revision"], first.Detail["source_revision"])
	e3bAssertStoredBalanceCheck(t, fx, c.Reference, first)
	requireEqual(t, "tasks after repeat", scalarInt(t, fx.s.store, `SELECT count(*) FROM task_notice`), tasks)
	requireEqual(t, "refund instructions after repeat", e3bTaskCount(t, fx, SuspensionTaskDestinationAccounting), int64(0))
}

// A balances gate answered from the ledger is stored whole: the check shows
// the same answer whose refund task was routed, and recording it again routes
// no second task.
func TestSuspensionBalancesGateStoresTheAnswerItRoutedFrom(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000621", "Lena", "Lima")
	c := e3bOpenCase(t, fx, "balances gate stores routed answer")
	failed := e3bRecordBalancesGate(t, fx, c.Reference, SuspensionCheckFailed)
	requireEqual(t, "manual outcome", failed.Outcome, SuspensionCheckFailed)

	seedBalance(t, fx.s, fx.vat.Reference, creditBalance("25.00"))
	fx.s.svc.payoutAccounts = testPayoutAccount(false)
	blocked := e3bRecordBalancesGate(t, fx, c.Reference, SuspensionCheckPassed)
	requireEqual(t, "missing payout", blocked.Outcome, SuspensionCheckFailed)
	requireEqual(t, "payout reason", blocked.Detail[balanceReasonField], DeregistrationReasonPayoutAccount)
	requireEqual(t, "blocked refund instructions", e3bTaskCount(t, fx, SuspensionTaskDestinationAccounting), int64(0))

	fx.s.svc.payoutAccounts = testPayoutAccount(true)
	routed := e3bRecordBalancesGate(t, fx, c.Reference, SuspensionCheckPassed)
	requireEqual(t, "routed outcome", routed.Outcome, SuspensionCheckPassed)
	requireEqual(t, "routed kind", routed.Detail["kind"], BalanceKindCredit)
	requireEqual(t, "routed route", routed.Detail["route"], SuspensionRouteRefund)
	e3bAssertStoredBalanceCheck(t, fx, c.Reference, routed)
	requireEqual(t, "refund instructions", e3bTaskCount(t, fx, SuspensionTaskDestinationAccounting), int64(1))

	seedBalance(t, fx.s, fx.vat.Reference, creditBalance("40.00"))
	again := e3bRecordBalancesGate(t, fx, c.Reference, SuspensionCheckPassed)
	requireEqual(t, "repeat source revision", again.Detail["source_revision"], routed.Detail["source_revision"])
	e3bAssertStoredBalanceCheck(t, fx, c.Reference, routed)
	requireEqual(t, "refund instructions after repeat", e3bTaskCount(t, fx, SuspensionTaskDestinationAccounting), int64(1))
}
