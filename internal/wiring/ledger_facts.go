package wiring

import (
	"context"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// LedgerFacts adapts Accounting's published queries for other modules.
type LedgerFacts struct {
	lines              accounting.BankStatementLinesQuery
	reservable         accounting.ReservableCreditQuery
	journalLock        accounting.JournalLockQuery
	returnCredit       accounting.ReturnCreditQuery
	arrears            accounting.ArrearsReportQuery
	refundLedger       accounting.RefundLedgerQuery
	workInFlight       accounting.WorkInFlightQuery
	reservableAccounts accounting.ReservableAccountsQuery
	planFacts          accounting.PlanFactsQuery
}

// NewLedgerFacts builds the ledger facts adapter from the Accounting store.
func NewLedgerFacts(st *store.Store, pack *countrypack.Pack) *LedgerFacts {
	return &LedgerFacts{
		lines:              accounting.BankStatementLinesQuery{Store: st, Pack: pack},
		reservable:         accounting.ReservableCreditQuery{Store: st, Pack: pack},
		journalLock:        accounting.JournalLockQuery{Store: st, Pack: pack},
		returnCredit:       accounting.ReturnCreditQuery{Store: st, Pack: pack},
		arrears:            accounting.ArrearsReportQuery{Store: st, Pack: pack},
		refundLedger:       accounting.RefundLedgerQuery{Store: st, Pack: pack},
		workInFlight:       accounting.WorkInFlightQuery{Store: st, Pack: pack},
		reservableAccounts: accounting.ReservableAccountsQuery{Store: st, Pack: pack},
		planFacts:          accounting.PlanFactsQuery{Store: st, Pack: pack},
	}
}

// BankStatementLines returns one bank account's lines after the given line id.
func (f *LedgerFacts) BankStatementLines(ctx context.Context,
	bankAccount string, afterLineID int64,
) ([]accounting.BankStatementLine, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return f.lines.BankStatementLines(ctx, bankAccount, afterLineID)
}

// ReservableCredit returns the credit a refund reservation can take on one
// account, split into lots free of a hold and lots under a hold.
func (f *LedgerFacts) ReservableCredit(ctx context.Context, account string) (accounting.ReservableCredit, error) {
	if err := ctx.Err(); err != nil {
		return accounting.ReservableCredit{}, err
	}
	return f.reservable.ReservableCredit(ctx, account)
}

// JournalLock returns whether an open root journal request holds the
// taxpayer's lock and names the request.
func (f *LedgerFacts) JournalLock(ctx context.Context, taxpayer string) (accounting.JournalLockFacts, error) {
	if err := ctx.Err(); err != nil {
		return accounting.JournalLockFacts{}, err
	}
	return f.journalLock.JournalLock(ctx, taxpayer)
}

// ReturnCredit returns the credit posted for one return version and whether a
// verification hold stands on it.
func (f *LedgerFacts) ReturnCredit(ctx context.Context, returnReference string, version int) (accounting.ReturnCredit, error) {
	if err := ctx.Err(); err != nil {
		return accounting.ReturnCredit{}, err
	}
	return f.returnCredit.ReturnCredit(ctx, returnReference, version)
}

// ArrearsReport returns the latest complete arrears report with its period revenue.
func (f *LedgerFacts) ArrearsReport(ctx context.Context) (accounting.ArrearsReport, error) {
	if err := ctx.Err(); err != nil {
		return accounting.ArrearsReport{}, err
	}
	return f.arrears.ArrearsReport(ctx)
}

// RefundLedger returns what the ledger holds for one refund reference: its
// reservation, its raised payable and the taxpayer journal lock.
func (f *LedgerFacts) RefundLedger(ctx context.Context, refundReference string) (accounting.RefundLedger, error) {
	if err := ctx.Err(); err != nil {
		return accounting.RefundLedger{}, err
	}
	return f.refundLedger.RefundLedger(ctx, refundReference)
}

// WorkInFlight lists the open refund references and active plan markers
// opened by one instruction source.
func (f *LedgerFacts) WorkInFlight(ctx context.Context, source string) ([]accounting.WorkInFlightItem, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return f.workInFlight.WorkInFlight(ctx, source)
}

// ReservableAccounts returns one page of accounts with reservable credit after
// the opaque cursor.
func (f *LedgerFacts) ReservableAccounts(ctx context.Context,
	cursor string, limit int,
) (accounting.ReservableAccountPage, error) {
	if err := ctx.Err(); err != nil {
		return accounting.ReservableAccountPage{}, err
	}
	return f.reservableAccounts.ReservableAccounts(ctx, cursor, limit)
}

// PlanFacts returns one account's open liabilities, holds and active plan at
// a recording cutoff.
func (f *LedgerFacts) PlanFacts(ctx context.Context, account string, cutoff time.Time) (accounting.PlanFacts, error) {
	if err := ctx.Err(); err != nil {
		return accounting.PlanFacts{}, err
	}
	return f.planFacts.PlanFacts(ctx, account, cutoff)
}

// PlanInstalments returns the whole instalment list of one plan reference.
func (f *LedgerFacts) PlanInstalments(ctx context.Context, planReference string) ([]accounting.PlanInstalment, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return f.planFacts.PlanInstalments(ctx, planReference)
}

// ActivePlanInstalments returns the whole instalment list of an account's
// active plan, empty when the account has no active plan.
func (f *LedgerFacts) ActivePlanInstalments(ctx context.Context, account string) ([]accounting.PlanInstalment, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return f.planFacts.ActivePlanInstalments(ctx, account)
}
