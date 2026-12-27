package registration

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

// Tax posted but not yet due is outside the balance until its due date. These
// tests cover the decision for the three closure gates: deregistration waits
// until it is paid, while suspension and office transfer show it to the officer.

const notYetDueAmount = "150.00"

func TestNotYetDueSnapshotIsStoredShownAndReplayed(t *testing.T) {
	t.Parallel()
	fx, _, vat := newVATTransfer(t)
	waiting := seedBalance(t, fx.s, vat, BalanceSnapshotRequest{SourceRevision: "rev-wait", NotYetDue: notYetDueAmount})
	requireEqual(t, "recorded not yet due", waiting.NotYetDue, notYetDueAmount)
	requireEqual(t, "recorded kind", waiting.Kind, BalanceKindNone)
	requireEqual(t, "recorded amount", waiting.Amount, "0.00")
	requireEqual(t, "stored figure", scalarInt(t, fx.s.store,
		`SELECT not_yet_due_minor FROM registration_balance_snapshot WHERE registration = $1 AND source_revision = 'rev-wait'`, vat), int64(15000))

	// A snapshot that omits the figure reads as zero.
	requireEqual(t, "omitted figure", seedBalance(t, fx.s, vat, zeroBalance()).NotYetDue, "0.00")

	// The same revision replays only with the same figure.
	assertStatus(t, postBalance(t, fx.s, vat, BalanceSnapshotRequest{SourceRevision: "rev-wait", NotYetDue: notYetDueAmount}), http.StatusOK)
	assertStatus(t, postBalance(t, fx.s, vat, BalanceSnapshotRequest{SourceRevision: "rev-wait", NotYetDue: "1.00"}), http.StatusConflict)
	for _, bad := range []string{"abc", "-1.00", "1.001"} {
		assertStatus(t, postBalance(t, fx.s, vat, BalanceSnapshotRequest{NotYetDue: bad}), http.StatusUnprocessableEntity)
	}
}

func TestNotYetDueBlocksDeregistrationUntilPaid(t *testing.T) {
	t.Parallel()
	fx := newE4cFixtureWithoutBalance(t, "000000961", "Nell", "Nimbus")
	now := fx.clock.Now()
	req := e4cProposeDeregistration(t, fx, "CESS-NOT-YET-DUE")

	seedBalance(t, fx.s, fx.vat.Reference, BalanceSnapshotRequest{NotYetDue: notYetDueAmount})
	e16hDailyRun(t, fx.s, now.Format(isoDateLayout), "not-yet-due-daily")
	requireEqual(t, "stored balance gate", e16hClosureGate(t, fx.s, req.Reference),
		SuspensionCheckFailed+":"+DeregistrationReasonPostedNotYetDue)
	rec := e16hClosureApprove(t, fx, req.Reference)
	assertStatus(t, rec, http.StatusConflict)
	requireTrue(t, "refusal names the reason",
		slices.Contains(e16hBlocking(t, rec), SuspensionCheckBalances+":"+DeregistrationReasonPostedNotYetDue))
	requireEqual(t, "gate detail carries the amount", scalarString(t, fx.s.store,
		`SELECT detail->'balances'->0->>'not_yet_due' FROM deregistration_clearance_gate WHERE case_ref = $1 AND gate_kind = 'balances'`, req.Reference), notYetDueAmount)
	requireEqual(t, "no refund request is raised", scalarInt(t, fx.s.store, `SELECT count(*) FROM deregistration_refund_request`), int64(0))

	// Once the tax is paid the same gate passes and approval completes.
	seedBalance(t, fx.s, fx.vat.Reference, zeroBalance())
	e16hDailyRun(t, fx.s, now.Format(isoDateLayout), "not-yet-due-paid")
	requireEqual(t, "paid balance gate", e16hClosureGate(t, fx.s, req.Reference),
		SuspensionCheckPassed+":"+DeregistrationReasonZeroBalance)
	assertStatus(t, e16hClosureApprove(t, fx, req.Reference), http.StatusOK)
	requireEqual(t, "taxpayer status", scalarString(t, fx.s.store, `SELECT status FROM taxpayer WHERE tin = $1`, fx.app.Taxpayer.TIN), TaxpayerStatusDeregistered)
}

func TestNotYetDueDoesNotBlockSuspensionButIsRecorded(t *testing.T) {
	t.Parallel()
	fx := newE4cFixtureWithoutBalance(t, "000000962", "Odile", "Opal")
	req := e3fProposeSuspension(t, fx.s, tokenMakerA, fx.app.Taxpayer.TIN, fx.vat.Reference)
	first, _, _ := e3fDecisionPaths(fx.app.Taxpayer.TIN, fx.vat.Reference, req.Reference)
	caseRef := requireSuspensionCaseReference(t, e3fApproveStatus(t, fx.s, first))
	seedBalance(t, fx.s, fx.vat.Reference, BalanceSnapshotRequest{NotYetDue: notYetDueAmount})

	check := e16hRecordGate(t, fx.s, caseRef, SuspensionCheckBalances)
	requireEqual(t, "balance gate outcome", check.Outcome, SuspensionCheckPassed)
	requireEqual(t, "recorded not yet due", check.Detail["not_yet_due"], any(notYetDueAmount))
	requireEqual(t, "recorded kind", check.Detail["kind"], any(BalanceKindNone))
	var stored map[string]any
	if err := json.Unmarshal([]byte(scalarString(t, fx.s.store,
		`SELECT detail::text FROM suspension_check WHERE case_ref = $1 AND check_kind = 'balances'`, caseRef)), &stored); err != nil {
		t.Fatal(err)
	}
	requireEqual(t, "stored not yet due", stored["not_yet_due"], any(notYetDueAmount))
}

func TestNotYetDueIsAWarningOnOfficeTransfer(t *testing.T) {
	t.Parallel()
	fx, _, vat := newVATTransfer(t)
	seedBalance(t, fx.s, vat, BalanceSnapshotRequest{NotYetDue: notYetDueAmount})
	c := fx.handOver(t)
	want := []TransferWarning{{Source: "balance", TaxType: "vat", NotYetDue: notYetDueAmount}}
	requireTrue(t, "handover warnings", slices.Equal(c.Warnings, want))
}

func TestNotYetDueBesideADebitOrCreditStaysOnTheWarning(t *testing.T) {
	t.Parallel()
	fx, _, vat := newVATTransfer(t)
	svc := fx.s.svc
	q := svc.balanceQuery(vat, "vat", fixedInstant)
	seedBalance(t, fx.s, vat, BalanceSnapshotRequest{Debit: "10.00", NotYetDue: notYetDueAmount})
	w, ok := svc.balanceWarning(t.Context(), fx.s.store, q)
	requireTrue(t, "debit and not yet due warning", ok && w == TransferWarning{
		Source: "balance", TaxType: "vat", BalanceKind: BalanceKindDebit, Amount: "10.00", NotYetDue: notYetDueAmount})
}

type notYetDuePort struct{ balance TaxTypeBalance }

func (p notYetDuePort) Balance(_ context.Context, q BalanceQuery) (TaxTypeBalance, error) {
	b := p.balance
	b.Registration, b.TaxType, b.Currency, b.Cutoff, b.SourceRevision = q.Registration, q.TaxType, q.Currency, q.Cutoff, "1"
	b.Debit, b.Credit, b.ReservedCredit, b.AvailableCredit, b.Amount, b.Kind = "0.00", "0.00", "0.00", "0.00", "0.00", BalanceKindNone
	return b, nil
}

func TestNotYetDueFromARemoteSourceIsValidated(t *testing.T) {
	t.Parallel()
	s := &Service{pack: &countrypack.Pack{Currency: "ABC", FractionalDigits: 2}}
	q := s.balanceQuery("reg-1", "vat", time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC))
	for name, want := range map[string]string{"": "0.00", "12.5": "12.50", "150.00": "150.00"} {
		s.balances = notYetDuePort{TaxTypeBalance{NotYetDue: name}}
		b, err := s.readBalance(t.Context(), nil, q)
		if err != nil || b.NotYetDue != want {
			t.Fatalf("not yet due %q read as %q, %v, want %q", name, b.NotYetDue, err, want)
		}
	}
	for _, bad := range []string{"abc", "-1.00", "1.234"} {
		s.balances = notYetDuePort{TaxTypeBalance{NotYetDue: bad}}
		if _, err := s.readBalance(t.Context(), nil, q); !errors.Is(err, ErrBalanceIncomplete) {
			t.Fatalf("not yet due %q = %v, want balance_incomplete", bad, err)
		}
	}
}

func TestNotYetDueBlocksEveryBalanceKindOfADeregistration(t *testing.T) {
	t.Parallel()
	p := &countrypack.Pack{Currency: "ABC", FractionalDigits: 2}
	p.Scheduling.DebitBalanceEnforcementDays = 10
	p.Deregistration.BalanceTolerance = "0.20"
	s := &Service{pack: p}
	text, tolerance, err := s.clearanceTolerance()
	if err != nil {
		t.Fatal(err)
	}
	in := deregistrationBalanceInput{toleranceText: text, tolerance: tolerance}
	for _, balance := range []TaxTypeBalance{
		{Kind: BalanceKindNone, Amount: "0.00", NotYetDue: "5.00"},
		{Kind: BalanceKindCredit, Amount: "9.00", NotYetDue: "5.00"},
		{Kind: BalanceKindDebit, Amount: "0.20", NotYetDue: "5.00", Currency: p.Currency},
	} {
		in.balance = balance
		detail, outcome, reason, err := s.evaluateDeregistrationBalanceTx(t.Context(), nil, in)
		if err != nil || outcome != SuspensionCheckFailed || reason != DeregistrationReasonPostedNotYetDue ||
			detail["not_yet_due"] != "5.00" || detail["reason"] != DeregistrationReasonPostedNotYetDue {
			t.Fatalf("%s balance with not yet due: %v, %q, %q, %v", balance.Kind, detail, outcome, reason, err)
		}
		if _, written := detail["write_off"]; written {
			t.Fatalf("a blocked balance is not written off: %v", detail)
		}
	}
	in.balance = TaxTypeBalance{Kind: BalanceKindDebit, Amount: "0.20", NotYetDue: "0.00", Currency: p.Currency}
	if _, outcome, reason, err := s.evaluateDeregistrationBalanceTx(t.Context(), nil, in); err != nil ||
		outcome != SuspensionCheckPassed || reason != DeregistrationReasonDebitWithinTolerance {
		t.Fatalf("zero not yet due changed the debit within tolerance: %q, %q, %v", outcome, reason, err)
	}
	in.balance = TaxTypeBalance{Kind: BalanceKindNone, NotYetDue: "x"}
	if _, _, _, err := s.evaluateDeregistrationBalanceTx(t.Context(), nil, in); err == nil {
		t.Fatal("an unreadable not yet due figure passed the gate")
	}
}
