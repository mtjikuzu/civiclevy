package registration

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

// newVATTransfer returns the fixture, its Filing simulation and the VAT
// registration reference, which starts with posted zero balance evidence.
func newVATTransfer(t *testing.T) (*e5bFixture, *LocalFilingSimulation, string) {
	t.Helper()
	filing := NewLocalFilingSimulation()
	s := newTestServerWith(t, WithFilingSimulation(filing))
	app := approveBusiness(t, s, "000000912", "Nora", "New", "500000.00", []any{})
	vat := activateTypes(t, s, app.Taxpayer.TIN, fixedInstant.Format(isoDateLayout), "vat")["vat"]
	seedZeroBalances(t, s, vat.Reference)
	c, err := s.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "open-e5i", app.Taxpayer.TIN, RelocationRequest{Address: relocationAddress("HOME"), Reason: "move"})
	if err != nil {
		t.Fatal(err)
	}
	return &e5bFixture{s: s, transfer: c, taxpayer: app.TaxpayerRef}, filing, vat.Reference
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
	fx, filing, vat := newVATTransfer(t)
	filing.SeedDraftReturn(fx.taxpayer, "vat", "draft-1")
	filing.SeedReturn(fx.taxpayer, "vat", OutstandingReturn{Obligation: "due-today", DueDate: fixedInstant.Format(isoDateLayout)})
	filing.SeedReturn(fx.taxpayer, "vat", OutstandingReturn{Obligation: "filed", DueDate: "2026-12-01"})
	filing.MarkFiled(fx.taxpayer, "vat", "filed")
	seedBalance(t, fx.s, vat, creditBalance("120.00"))
	c, err := fx.approveWith(t, testPrincipal(t, tokenSupervisor), "approve-warnings")
	want := []TransferWarning{{Source: "draft_returns", TaxType: "vat", Reference: "draft-1"}, {Source: "balance", TaxType: "vat", BalanceKind: BalanceKindCredit, Amount: "120.00"}}
	if err != nil || c.State != TransferStateTransferred || !slices.Equal(c.Warnings, want) {
		t.Fatalf("handover = %+v, %v", c, err)
	}
	seedBalance(t, fx.s, vat, zeroBalance())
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
	fx, _, vat := newVATTransfer(t)
	svc := fx.s.svc
	q := svc.balanceQuery(vat, "vat", fixedInstant)
	if _, ok := svc.balanceWarning(t.Context(), fx.s.store, q); ok {
		t.Fatal("warning for zero")
	}
	seedBalance(t, fx.s, vat, debitBalance("10.00"))
	if w, ok := svc.balanceWarning(t.Context(), fx.s.store, q); !ok || w.Amount != "10.00" || w.BalanceKind != BalanceKindDebit {
		t.Fatalf("debit warning = %+v", w)
	}
	svc.balances = nil
	if w, ok := svc.balanceWarning(t.Context(), fx.s.store, q); !ok || !w.Unavailable {
		t.Fatalf("missing source = %+v", w)
	}
}
