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
// for a business with VAT active. Filing is the simulated adapter, seeded by
// each test; balances are snapshots posted through the Accounting route.

// newVATTransfer returns the fixture, its Filing simulation and the VAT
// registration reference, which starts with posted zero balance evidence.
func newVATTransfer(t *testing.T) (*e5bFixture, *LocalFilingSimulation, string) {
	t.Helper()
	filing := NewLocalFilingSimulation()
	s := newTestServerWith(t, WithFilingSimulation(filing))
	app := approveBusiness(t, s, "000000912", "Nora", "New", "500000.00", []any{})
	vat := activateTypes(t, s, app.Taxpayer.TIN, fixedInstant.Format(isoDateLayout), "vat")["vat"]
	seedZeroBalances(t, s, vat.Reference)
	return openE5bFixture(t, s, nil, nil, app), filing, vat.Reference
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
	fx, filing, vat := newVATTransfer(t)
	filing.SeedDraftReturn(fx.taxpayer, "vat", "draft-1")
	filing.SeedReturn(fx.taxpayer, "vat", OutstandingReturn{Obligation: "due-today", DueDate: fixedInstant.Format(isoDateLayout)})
	filing.SeedReturn(fx.taxpayer, "vat", OutstandingReturn{Obligation: "filed", DueDate: "2026-12-01"})
	filing.MarkFiled(fx.taxpayer, "vat", "filed")
	seedBalance(t, fx.s, vat, creditBalance("120.00"))
	c := fx.handOver(t)
	want := []TransferWarning{{Source: "draft_returns", TaxType: "vat", Reference: "draft-1"}, {Source: "balance", TaxType: "vat", BalanceKind: BalanceKindCredit, Amount: "120.00"}}
	requireTrue(t, "handover warnings", slices.Equal(c.Warnings, want))
	seedBalance(t, fx.s, vat, zeroBalance())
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
