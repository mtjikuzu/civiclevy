package registration

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

func newVATTransfer(t *testing.T) (*e5bFixture, *LocalFilingSimulation, *testBalances) {
	t.Helper()
	filing := NewLocalFilingSimulation()
	balances := newTestBalances()
	s := newTestServerWith(t, WithFilingSimulation(filing), WithBalancePort(balances))
	app := approveBusiness(t, s, "000000912", "Nora", "New", "500000.00", []any{})
	activateTypes(t, s, app.Taxpayer.TIN, fixedInstant.Format(isoDateLayout), "vat")
	c, err := s.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "open-e5i", app.Taxpayer.TIN, RelocationRequest{Address: relocationAddress("HOME"), Reason: "move"})
	if err != nil {
		t.Fatal(err)
	}
	return &e5bFixture{s: s, transfer: c, taxpayer: app.TaxpayerRef}, filing, balances
}

func TestE5iOverdueUnfiledVATBlocksLosingOfficeApproval(t *testing.T) {
	t.Parallel()
	fx, filing, _ := newVATTransfer(t)
	filing.SeedReturn(fx.taxpayer, "vat", OutstandingReturn{Obligation: "vat-nov", PeriodStart: "2026-11-01", PeriodEnd: "2026-11-30", DueDate: "2026-12-14"})
	_, err := fx.approveWith(t, testPrincipal(t, tokenSupervisor), "approve-e5i")
	var blocked *TransferBlockedError
	if !errors.As(err, &blocked) || !strings.Contains(err.Error(), "2026-11-01/2026-11-30") {
		t.Fatalf("expected November VAT blocker, got %v", err)
	}
	if fx.transferState(t) != TransferStatePending || fx.grantCount(t) != 0 || fx.acceptanceTaskCount(t) != 0 {
		t.Fatal("blocked handover changed state or granted access")
	}
}

func TestE5iDraftAndCreditPersistOnTransferredHandover(t *testing.T) {
	t.Parallel()
	fx, filing, balances := newVATTransfer(t)
	filing.SeedDraftReturn(fx.taxpayer, "vat", "draft-1")
	filing.SeedReturn(fx.taxpayer, "vat", OutstandingReturn{Obligation: "due-today", DueDate: fixedInstant.Format(isoDateLayout)})
	filing.SeedReturn(fx.taxpayer, "vat", OutstandingReturn{Obligation: "filed", DueDate: "2026-12-01"})
	filing.MarkFiled(fx.taxpayer, "vat", "filed")
	balances.SeedBalance(TaxTypeBalance{TaxType: "vat", Kind: BalanceKindCredit, Amount: "120.00"})
	c, err := fx.approveWith(t, testPrincipal(t, tokenSupervisor), "approve-warnings")
	want := []TransferWarning{{Source: "draft_returns", TaxType: "vat", Reference: "draft-1"}, {Source: "balance", TaxType: "vat", BalanceKind: BalanceKindCredit, Amount: "120.00"}}
	if err != nil || c.State != TransferStateTransferred || !slices.Equal(c.Warnings, want) {
		t.Fatalf("handover = %+v, %v", c, err)
	}
	balances.ClearBalance("vat")
	tasks, err := fx.s.svc.ListTransferAcceptanceTasks(t.Context(), e5bSupervisorB, "read-warnings")
	if err != nil || len(tasks) != 1 || !slices.Equal(tasks[0].Warnings, want) {
		t.Fatalf("acceptance tasks = %+v, %v", tasks, err)
	}
}

type unavailableDrafts struct{ *LocalFilingSimulation }

func (unavailableDrafts) DraftReturns(context.Context, FilingQuery) ([]string, error) {
	return nil, errors.New("draft service offline")
}

func TestE5iSourceFailuresAndUnpreparedObligations(t *testing.T) {
	t.Parallel()
	fx, filing, _ := newVATTransfer(t)
	actor := testPrincipal(t, tokenSupervisor)
	svc := fx.s.svc
	svc.filing = nil
	if _, err := fx.approveWith(t, actor, "missing-filing"); err == nil {
		t.Fatal("missing filing adapter allowed approval")
	}
	down := errors.New("filing offline")
	svc.filing = e3aFailingFiling{err: down}
	if _, err := fx.approveWith(t, actor, "failed-filing"); !errors.Is(err, down) || fx.transferState(t) != TransferStatePending {
		t.Fatalf("filing failure = %v", err)
	}
	svc.filing = unavailableDrafts{filing}
	svc.balances = e3bFailingBalance{err: errors.New("balance offline")}
	filing.SeedMissingReturn(fx.taxpayer, "vat", OutstandingReturn{Obligation: "missing-vat", DueDate: "2026-12-14"})
	_, err := fx.approveWith(t, actor, "missing-return")
	var blocked *TransferBlockedError
	if !errors.As(err, &blocked) || !slices.Equal(blocked.OverduePeriods, []string{"vat missing-vat"}) || len(filing.PreparedReturns()) != 0 {
		t.Fatalf("missing period check = %v", err)
	}
	filing.SeedReturn(fx.taxpayer, "vat", OutstandingReturn{Obligation: "missing-vat", DueDate: "2026-12-14"})
	filing.MarkFiled(fx.taxpayer, "vat", "missing-vat")
	c, err := fx.approveWith(t, actor, "warnings-offline")
	want := []TransferWarning{{Source: "draft_returns", TaxType: "vat", Unavailable: true}, {Source: "balance", TaxType: "vat", Unavailable: true}}
	if err != nil || c.State != TransferStateTransferred || !slices.Equal(c.Warnings, want) {
		t.Fatalf("warning source failures = %+v, %v", c, err)
	}
}

func TestE5iBalanceWarnings(t *testing.T) {
	t.Parallel()
	balances := newTestBalances()
	svc := &Service{balances: balances}
	q := BalanceQuery{TaxType: "vat", Registration: "vat-1", Currency: "ABC", FractionalDigits: 2, Cutoff: fixedInstant}
	balances.SeedBalance(TaxTypeBalance{TaxType: q.TaxType, Kind: BalanceKindNone, Amount: "0.00"})
	if _, ok := svc.balanceWarning(t.Context(), q); ok {
		t.Fatal("warning for zero")
	}
	balances.SeedBalance(TaxTypeBalance{TaxType: q.TaxType, Kind: BalanceKindDebit, Amount: "10.00"})
	if w, ok := svc.balanceWarning(t.Context(), q); !ok || w.Amount != "10.00" || w.BalanceKind != BalanceKindDebit {
		t.Fatalf("debit warning = %+v", w)
	}
	svc.balances = nil
	if w, ok := svc.balanceWarning(t.Context(), q); !ok || !w.Unavailable {
		t.Fatalf("missing source = %+v", w)
	}
}
