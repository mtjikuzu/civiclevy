package registration

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestE16hMissingBalanceBlocksClosure(t *testing.T) {
	t.Parallel()
	fx := newE4cFixture(t, "000000951", "Una", "Umber")
	fx.s.svc.balances = NewLocalBalanceAdapter()
	req := e4cProposeDeregistration(t, fx, "CESS-E16H")
	clearance := e4cClearance(t, fx, req.Reference)
	r4cAssertGate(t, clearance, SuspensionCheckBalances, SuspensionCheckFailed, "balance_unavailable")
	e4cAssertBlockedApproval(t, e4cAttemptApproval(t, fx, req.Reference))
}

// testBalances simulates a responding source for existing journey fixtures.
// The real local adapter always needs an explicitly seeded dated snapshot.
type testBalances map[string]TaxTypeBalance

func newTestBalances() *testBalances                 { return &testBalances{} }
func (a *testBalances) SeedBalance(b TaxTypeBalance) { (*a)[b.TaxType] = b }
func (a *testBalances) ClearBalance(taxType string)  { delete(*a, taxType) }
func zeroEvidence(q BalanceQuery) TaxTypeBalance {
	return TaxTypeBalance{Registration: q.Registration, TaxType: q.TaxType, Currency: q.Currency, Cutoff: q.Cutoff, SourceRevision: "rev-1", Debit: "0", Credit: "0", ReservedCredit: "0"}
}
func (a *testBalances) Balance(_ context.Context, q BalanceQuery) (TaxTypeBalance, error) {
	b := zeroEvidence(q)
	if v, ok := (*a)[q.TaxType]; ok {
		b.Unpaid, b.PaymentNoticeDate = v.Unpaid, v.PaymentNoticeDate
		if v.Kind == BalanceKindCredit {
			b.Credit = v.Amount
		} else {
			b.Debit = v.Amount
		}
	}
	return q.snapshot(b)
}

func TestE16hOnlyConfirmedRegistrationPasses(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000951", "Una", "Umber")
	svc := fx.s.svc
	adapter := NewLocalBalanceAdapter()
	svc.balances = adapter
	c := e3bOpenCase(t, fx, "balance check")
	q := svc.balanceQuery(c.Registration, c.TaxType, fixedInstant)
	other := q
	other.Registration = "other-vat"
	adapter.SeedBalance(zeroEvidence(other))
	confirmed, err := svc.evaluateBalancesCheck(t.Context(), nil, &SuspensionCase{Registration: other.Registration, TaxType: other.TaxType}, typeActionContext{}, fixedInstant)
	if err != nil || confirmed.Outcome != SuspensionCheckPassed || confirmed.Detail["source_revision"] != "rev-1" || confirmed.Detail["amount"] != "0.00" {
		t.Fatalf("confirmed zero = %+v, %v", confirmed, err)
	}
	manual, err := svc.RecordSuspensionGate(t.Context(), e3bFinalChecker, "manual", c.Reference, SuspensionCheckBalances, SuspensionGateDecisionRequest{Outcome: e3bStringPtr(SuspensionCheckPassed)})
	if err != nil || e3bFindCheck(t, manual.Checks, SuspensionCheckBalances).Outcome != SuspensionCheckFailed {
		t.Fatalf("manual pass without evidence = %+v, %v", manual, err)
	}
	assertGate := func(want, reason string) {
		t.Helper()
		check := e3bFindCheck(t, e3bEvaluate(t, fx, c.Reference).Checks, SuspensionCheckBalances)
		if check.Outcome != want || (reason != "" && check.Detail["reason"] != reason) {
			t.Fatalf("balance gate = %+v, want %s %s", check, want, reason)
		}
	}
	assertGate(SuspensionCheckFailed, balanceUnavailable)
	b := zeroEvidence(q)
	b.Cutoff = b.Cutoff.Add(-time.Second)
	adapter.SeedBalance(b)
	assertGate(SuspensionCheckFailed, balanceStale)
	b = zeroEvidence(q)
	b.Credit = ""
	adapter.SeedBalance(b)
	assertGate(SuspensionCheckFailed, balanceIncomplete)
	svc.balances = e3bFailingBalance{err: errors.New("offline")}
	assertGate(SuspensionCheckFailed, balanceUnavailable)
	svc.balances = adapter
	adapter.SeedBalance(zeroEvidence(q))
	assertGate(SuspensionCheckPassed, "")
	adapter.ClearBalance(q.Registration, q.Currency)
	_, err = svc.ApproveSuspensionCase(t.Context(), e3bFinalChecker, "approve", c.Reference, SuspensionCaseDecisionRequest{})
	var blocked *SuspensionBlockedError
	if !errors.As(err, &blocked) {
		t.Fatalf("approval after evidence removed = %v", err)
	}
}

func TestE16hCreditReservationRemainsVisible(t *testing.T) {
	t.Parallel()
	q := BalanceQuery{Registration: "vat-1", TaxType: "vat", Currency: "ABC", Cutoff: fixedInstant, FractionalDigits: 2}
	b := zeroEvidence(q)
	b.Credit, b.ReservedCredit, b.ActivePlan = "100", "30", "plan-1"
	adapter := NewLocalBalanceAdapter()
	adapter.SeedBalance(b)
	got, err := adapter.Balance(t.Context(), q)
	if err != nil || got.Amount != "100.00" || got.Kind != BalanceKindCredit || got.ReservedCredit != "30" || got.AvailableCredit != "70.00" || got.ActivePlan != "plan-1" {
		t.Fatalf("credit = %+v, %v", got, err)
	}
}

func TestE16hRejectInconsistentEvidence(t *testing.T) {
	t.Parallel()
	q := BalanceQuery{Registration: "reg", Currency: "ABC", TaxType: "vat", Cutoff: fixedInstant}
	for name, change := range map[string]func(*TaxTypeBalance){
		"registration": func(b *TaxTypeBalance) { b.Registration = "another" },
		"currency":     func(b *TaxTypeBalance) { b.Currency = "DEF" },
		"type":         func(b *TaxTypeBalance) { b.TaxType = "other" },
		"revision":     func(b *TaxTypeBalance) { b.SourceRevision = " " },
		"cutoff":       func(b *TaxTypeBalance) { b.Cutoff = time.Time{} },
		"scale":        func(b *TaxTypeBalance) { b.Debit = "1.1" },
		"negative":     func(b *TaxTypeBalance) { b.Credit = "-1" },
		"reservation":  func(b *TaxTypeBalance) { b.Credit = "100"; b.Debit = "80"; b.ReservedCredit = "30" },
		"net":          func(b *TaxTypeBalance) { b.Amount = "1" },
		"side":         func(b *TaxTypeBalance) { b.Kind = BalanceKindCredit },
		"available":    func(b *TaxTypeBalance) { b.AvailableCredit = "1" },
	} {
		b := zeroEvidence(q)
		change(&b)
		if _, err := q.snapshot(b); !errors.Is(err, errIncompleteBalance) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestE16hReservedCreditDoesNotDispatchRefund(t *testing.T) {
	t.Parallel()
	fx := newE4cFixture(t, "000000951", "Una", "Umber")
	adapter := NewLocalBalanceAdapter()
	fx.s.svc.balances = adapter
	b := zeroEvidence(fx.s.svc.balanceQuery(fx.vat.Reference, fx.vat.Type, fx.clock.Now()))
	b.Credit, b.ReservedCredit = "100", "30"
	adapter.SeedBalance(b)
	req := e4cProposeDeregistration(t, fx, "CESS-RESERVED")
	r4cAssertGate(t, e4cClearance(t, fx, req.Reference), SuspensionCheckBalances, SuspensionCheckFailed, "credit_reserved")
	if n := e4cTaskCount(t, fx, DeregistrationTaskDestinationAccounting, DeregistrationTaskActionRefund); n != 0 {
		t.Fatalf("refund tasks = %d", n)
	}
}
