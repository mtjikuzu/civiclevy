package registration

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/api"
)

// E5i evidence runs through the relocation, approve and acceptance-task routes
// for a business with VAT active. The filing and balance sources are the
// simulated adapters, seeded by each test.

func newVATTransfer(t *testing.T) (*e5bFixture, *LocalFilingSimulation, *testBalances) {
	t.Helper()
	filing := NewLocalFilingSimulation()
	balances := newTestBalances()
	s := newTestServerWith(t, WithFilingSimulation(filing), WithBalancePort(balances))
	app := approveBusiness(t, s, "000000912", "Nora", "New", "500000.00", []any{})
	activateTypes(t, s, app.Taxpayer.TIN, fixedInstant.Format(isoDateLayout), "vat")
	return openE5bFixture(t, s, nil, nil, app), filing, balances
}

// TestE5iOverdueUnfiledVATBlocksLosingOfficeApproval: given one overdue
// unfiled VAT period, the approval answers 409 naming the period, and the case
// stays pending with nothing handed over.
func TestE5iOverdueUnfiledVATBlocksLosingOfficeApproval(t *testing.T) {
	t.Parallel()
	fx, filing, _ := newVATTransfer(t)
	filing.SeedReturn(fx.taxpayer, "vat", OutstandingReturn{Obligation: "vat-nov", PeriodStart: "2026-11-01", PeriodEnd: "2026-11-30", DueDate: "2026-12-14"})
	e5AssertBlocked(t, fx.approve(t, tokenSupervisor, 1), api.FieldError{
		Pointer: "/overdue_periods", Reason: "overdue_unfiled_period", Detail: "vat vat-nov 2026-11-01/2026-11-30",
	})
	fx.assertStillPending(t)
}

// TestE5iDraftAndCreditPersistOnTransferredHandover: given a draft return and a
// credit balance but no blockers, the approval hands over with both warnings,
// and the destination supervisor's task shows the warnings recorded at
// handover even after the balance clears.
func TestE5iDraftAndCreditPersistOnTransferredHandover(t *testing.T) {
	t.Parallel()
	fx, filing, balances := newVATTransfer(t)
	filing.SeedDraftReturn(fx.taxpayer, "vat", "draft-1")
	filing.SeedReturn(fx.taxpayer, "vat", OutstandingReturn{Obligation: "due-today", DueDate: fixedInstant.Format(isoDateLayout)})
	filing.SeedReturn(fx.taxpayer, "vat", OutstandingReturn{Obligation: "filed", DueDate: "2026-12-01"})
	filing.MarkFiled(fx.taxpayer, "vat", "filed")
	balances.SeedBalance(TaxTypeBalance{TaxType: "vat", Kind: BalanceKindCredit, Amount: "120.00"})
	c := fx.handOver(t)
	want := []TransferWarning{{Source: "draft_returns", TaxType: "vat", Reference: "draft-1"}, {Source: "balance", TaxType: "vat", BalanceKind: BalanceKindCredit, Amount: "120.00"}}
	requireTrue(t, "handover warnings", slices.Equal(c.Warnings, want))
	balances.ClearBalance("vat")
	tasks := e5AcceptanceTasks(t, fx.s, tokenSupervisorB)
	requireEqual(t, "acceptance tasks", len(tasks), 1)
	requireTrue(t, "task warnings recorded at handover", slices.Equal(tasks[0].Warnings, want))
}

type unavailableDrafts struct{ *LocalFilingSimulation }

func (unavailableDrafts) DraftReturns(context.Context, FilingQuery) ([]string, error) {
	return nil, errors.New("draft service offline")
}

// TestE5iSourceFailuresAndUnpreparedObligations: a missing or failing filing
// source fails closed with 500; a missing return still blocks without
// preparing one; unavailable warning sources are listed on the handover.
func TestE5iSourceFailuresAndUnpreparedObligations(t *testing.T) {
	t.Parallel()
	fx, filing, _ := newVATTransfer(t)
	svc := fx.s.svc
	svc.filing = nil
	assertStatus(t, fx.approve(t, tokenSupervisor, 1), http.StatusInternalServerError)
	svc.filing = e3aFailingFiling{err: errors.New("filing offline")}
	assertStatus(t, fx.approve(t, tokenSupervisor, 1), http.StatusInternalServerError)
	fx.assertStillPending(t)

	svc.filing = unavailableDrafts{filing}
	svc.balances = e3bFailingBalance{err: errors.New("balance offline")}
	filing.SeedMissingReturn(fx.taxpayer, "vat", OutstandingReturn{Obligation: "missing-vat", DueDate: "2026-12-14"})
	e5AssertBlocked(t, fx.approve(t, tokenSupervisor, 1), api.FieldError{
		Pointer: "/overdue_periods", Reason: "overdue_unfiled_period", Detail: "vat missing-vat",
	})
	requireEqual(t, "prepared returns", len(filing.PreparedReturns()), 0)

	filing.SeedReturn(fx.taxpayer, "vat", OutstandingReturn{Obligation: "missing-vat", DueDate: "2026-12-14"})
	filing.MarkFiled(fx.taxpayer, "vat", "missing-vat")
	c := fx.handOver(t)
	want := []TransferWarning{{Source: "draft_returns", TaxType: "vat", Unavailable: true}, {Source: "balance", TaxType: "vat", Unavailable: true}}
	requireTrue(t, "unavailable warning sources", slices.Equal(c.Warnings, want))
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
