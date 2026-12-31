package wiring

import (
	"context"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

var _ payments.LedgerFacts = (*LedgerFacts)(nil)
var _ payments.BankLineBacklog = (*LedgerFacts)(nil)

// LedgerFacts adapts Accounting's published queries for other modules.
type LedgerFacts struct {
	lines              accounting.BankStatementLinesQuery
	refundable         accounting.RefundableBalanceQuery
	reservable         accounting.ReservableCreditQuery
	journalLock        accounting.JournalLockQuery
	returnCredit       accounting.ReturnCreditQuery
	arrears            accounting.ArrearsReportQuery
	refundLedger       accounting.RefundLedgerQuery
	workInFlight       accounting.WorkInFlightQuery
	reservableAccounts accounting.ReservableAccountsQuery
	planFacts          accounting.PlanFactsQuery
	receiptTotals      accounting.ReceiptTotalsQuery
	receiptReferences  accounting.ReceiptReferencesQuery
	openLiabilities    accounting.OpenLiabilitiesQuery
}

// NewLedgerFacts builds the ledger facts adapter from the Accounting store.
func NewLedgerFacts(st *store.Store, pack *countrypack.Pack) *LedgerFacts {
	return &LedgerFacts{
		lines:              accounting.BankStatementLinesQuery{Store: st, Pack: pack},
		refundable:         accounting.RefundableBalanceQuery{Store: st, Pack: pack},
		reservable:         accounting.ReservableCreditQuery{Store: st, Pack: pack},
		journalLock:        accounting.JournalLockQuery{Store: st, Pack: pack},
		returnCredit:       accounting.ReturnCreditQuery{Store: st, Pack: pack},
		arrears:            accounting.ArrearsReportQuery{Store: st, Pack: pack},
		refundLedger:       accounting.RefundLedgerQuery{Store: st, Pack: pack},
		workInFlight:       accounting.WorkInFlightQuery{Store: st, Pack: pack},
		reservableAccounts: accounting.ReservableAccountsQuery{Store: st, Pack: pack},
		planFacts:          accounting.PlanFactsQuery{Store: st, Pack: pack},
		receiptTotals:      accounting.ReceiptTotalsQuery{Store: st, Pack: pack},
		receiptReferences:  accounting.ReceiptReferencesQuery{Store: st, Pack: pack},
		openLiabilities:    accounting.OpenLiabilitiesQuery{Store: st, Pack: pack},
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

// RefundableBalance returns a taxpayer's accounts, collectable debt and
// refundable net credit at one recording cutoff.
func (f *LedgerFacts) RefundableBalance(ctx context.Context,
	taxpayer string, cutoff time.Time,
) (payments.RefundableBalance, error) {
	if err := ctx.Err(); err != nil {
		return payments.RefundableBalance{}, err
	}
	balance, err := f.refundable.RefundableBalance(ctx, taxpayer, cutoff)
	if err != nil {
		return payments.RefundableBalance{}, err
	}
	return paymentsRefundableBalance(balance), nil
}

func paymentsRefundableBalance(b accounting.ConsolidatedBalance) payments.RefundableBalance {
	accounts := make([]payments.RefundableAccount, 0, len(b.Accounts))
	for _, account := range b.Accounts {
		accounts = append(accounts, payments.RefundableAccount{
			AccountReference:      account.Reference,
			RegistrationReference: account.Registration,
			TaxType:               account.TaxType,
			Office:                account.Office,
			Credit:                account.Credit,
			ReservedCredit:        account.ReservedCredit,
			AvailableCredit:       account.AvailableCredit,
			NotYetDue:             account.NotYetDue,
		})
	}
	return payments.RefundableBalance{
		Taxpayer:            b.Taxpayer,
		Currency:            b.Currency,
		Cutoff:              b.Cutoff,
		CollectableDebt:     b.CollectableArrears,
		RefundableNetCredit: b.RefundableNetCredit,
		Accounts:            accounts,
	}
}

// ReservableCredit returns the credit a refund reservation can take on one
// account, split into lots free of a hold and lots under a hold.
func (f *LedgerFacts) ReservableCredit(ctx context.Context, account string) (payments.ReservableCredit, error) {
	if err := ctx.Err(); err != nil {
		return payments.ReservableCredit{}, err
	}
	credit, err := f.reservable.ReservableCredit(ctx, account)
	if err != nil {
		return payments.ReservableCredit{}, err
	}
	return paymentsReservableCredit(credit), nil
}

func paymentsReservableCredit(c accounting.ReservableCredit) payments.ReservableCredit {
	lots := make([]payments.ReservableCreditLot, 0, len(c.Credits))
	for _, credit := range c.Credits {
		lots = append(lots, payments.ReservableCreditLot{
			CreditReference: credit.CreditReference,
			Amount:          credit.Amount,
			Origin:          credit.Origin,
			ReturnReference: credit.ReturnReference,
			Version:         credit.Version,
			Held:            credit.Held,
		})
	}
	return payments.ReservableCredit{
		AccountReference: c.AccountReference,
		Currency:         c.Currency,
		Reservable:       c.Reservable,
		Free:             c.Free,
		Held:             c.Held,
		Credits:          lots,
	}
}

// JournalLock returns whether an open root journal request holds the
// taxpayer's lock and names the request.
func (f *LedgerFacts) JournalLock(ctx context.Context, taxpayer string) (payments.JournalLock, error) {
	if err := ctx.Err(); err != nil {
		return payments.JournalLock{}, err
	}
	lock, err := f.journalLock.JournalLock(ctx, taxpayer)
	if err != nil {
		return payments.JournalLock{}, err
	}
	return paymentsJournalLock(lock), nil
}

func paymentsJournalLock(lock accounting.JournalLockFacts) payments.JournalLock {
	return payments.JournalLock{
		Taxpayer: lock.Taxpayer,
		Held:     lock.Held,
		Request:  lock.Request,
	}
}

// ReturnCredit returns the credit posted for one return version and whether a
// verification hold stands on it.
func (f *LedgerFacts) ReturnCredit(ctx context.Context,
	returnReference string, version int,
) (payments.ReturnCredit, error) {
	if err := ctx.Err(); err != nil {
		return payments.ReturnCredit{}, err
	}
	credit, err := f.returnCredit.ReturnCredit(ctx, returnReference, version)
	if err != nil {
		return payments.ReturnCredit{}, err
	}
	return paymentsReturnCredit(credit), nil
}

func paymentsReturnCredit(credit accounting.ReturnCredit) payments.ReturnCredit {
	return payments.ReturnCredit{
		ReturnReference: credit.ReturnReference,
		Version:         credit.Version,
		CreditReference: credit.CreditReference,
		Held:            credit.Held,
	}
}

// ArrearsReport returns the latest complete arrears report with its period revenue.
func (f *LedgerFacts) ArrearsReport(ctx context.Context) (payments.ArrearsReport, error) {
	if err := ctx.Err(); err != nil {
		return payments.ArrearsReport{}, err
	}
	report, err := f.arrears.ArrearsReport(ctx)
	if err != nil {
		return payments.ArrearsReport{}, err
	}
	return paymentsArrearsReport(report), nil
}

func paymentsArrearsReport(report accounting.ArrearsReport) payments.ArrearsReport {
	bands := make([]payments.ArrearsAgeBand, 0, len(report.AgeBands))
	for _, band := range report.AgeBands {
		item := payments.ArrearsAgeBand{Code: band.Code, FromDays: band.FromDays}
		if band.ToDays != nil {
			to := *band.ToDays
			item.ToDays = &to
		}
		bands = append(bands, item)
	}
	stock := make([]payments.ArrearsStockRow, 0, len(report.Stock))
	for _, row := range report.Stock {
		stock = append(stock, payments.ArrearsStockRow{
			TaxType: row.TaxType, AgeBand: row.AgeBand,
			Category: row.Category, Amount: row.Amount,
		})
	}
	var revenue map[string]string
	if report.RevenueByTreasuryCode != nil {
		revenue = make(map[string]string, len(report.RevenueByTreasuryCode))
		for code, amount := range report.RevenueByTreasuryCode {
			revenue[code] = amount
		}
	}
	return payments.ArrearsReport{
		Currency: report.Currency, Cutoff: report.Cutoff, Period: report.Period,
		PeriodState: report.PeriodState, Total: report.Total, AgeBands: bands,
		Stock: stock, RevenueByTreasuryCode: revenue,
	}
}

// RefundLedger returns what the ledger holds for one refund reference: its
// reservation, set-offs and raised payable.
func (f *LedgerFacts) RefundLedger(ctx context.Context, refundReference string) (payments.RefundLedger, error) {
	if err := ctx.Err(); err != nil {
		return payments.RefundLedger{}, err
	}
	ledger, err := f.refundLedger.RefundLedger(ctx, refundReference)
	if err != nil {
		return payments.RefundLedger{}, err
	}
	return paymentsRefundLedger(ledger), nil
}

func paymentsRefundLedger(ledger accounting.RefundLedger) payments.RefundLedger {
	out := payments.RefundLedger{
		RefundReference: ledger.RefundReference, TaxpayerReference: ledger.TaxpayerReference,
		AccountReference: ledger.AccountReference, RegistrationReference: ledger.RegistrationReference,
		TaxType: ledger.TaxType, Currency: ledger.Currency, VoucherNumber: ledger.VoucherNumber,
		SetOffs: make([]payments.RefundLedgerSetOff, 0, len(ledger.SetOffs)),
	}
	if ledger.Reservation != nil {
		out.Reservation = &payments.RefundLedgerReservation{
			Amount: ledger.Reservation.Amount, State: ledger.Reservation.State,
		}
		for _, credit := range ledger.Reservation.Credits {
			out.Reservation.Credits = append(out.Reservation.Credits, payments.RefundLedgerCredit{
				CreditReference: credit.CreditReference, Amount: credit.Amount,
				ReturnReference: credit.ReturnReference, Version: credit.Version,
			})
		}
	}
	for _, setOff := range ledger.SetOffs {
		out.SetOffs = append(out.SetOffs, payments.RefundLedgerSetOff{
			LiabilityReference: setOff.LiabilityReference, TaxType: setOff.TaxType, Amount: setOff.Amount,
		})
	}
	if ledger.Payable != nil {
		out.Payable = &payments.RefundLedgerPayable{
			Amount: ledger.Payable.Amount, Interest: ledger.Payable.Interest, State: ledger.Payable.State,
		}
	}
	return out
}

// WorkInFlight lists the open refund references, active plan markers and
// outstanding problem reports held for one instruction source.
func (f *LedgerFacts) WorkInFlight(ctx context.Context, source string) ([]payments.WorkInFlightItem, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	items, err := f.workInFlight.WorkInFlight(ctx, source)
	if err != nil {
		return nil, err
	}
	out := make([]payments.WorkInFlightItem, 0, len(items))
	for _, item := range items {
		out = append(out, payments.WorkInFlightItem{
			Source: item.Source, Kind: item.Kind, Reference: item.Reference,
		})
	}
	return out, nil
}

// ReservableAccounts returns one page of accounts with reservable credit after
// the opaque cursor.
func (f *LedgerFacts) ReservableAccounts(ctx context.Context,
	cursor string, limit int,
) (payments.ReservableAccountPage, error) {
	if err := ctx.Err(); err != nil {
		return payments.ReservableAccountPage{}, err
	}
	page, err := f.reservableAccounts.ReservableAccounts(ctx, cursor, limit)
	if err != nil {
		return payments.ReservableAccountPage{}, err
	}
	out := payments.ReservableAccountPage{NextCursor: page.NextCursor}
	for _, a := range page.Accounts {
		out.Accounts = append(out.Accounts, payments.ReservableAccount{
			TaxpayerReference: a.TaxpayerReference, Credit: paymentsReservableCredit(a.ReservableCredit),
		})
	}
	return out, nil
}

// PlanFacts returns one account's open liabilities, holds and active plan at
// a recording cutoff.
func (f *LedgerFacts) PlanFacts(ctx context.Context, account string, cutoff time.Time) (payments.PlanFacts, error) {
	if err := ctx.Err(); err != nil {
		return payments.PlanFacts{}, err
	}
	facts, err := f.planFacts.PlanFacts(ctx, account, cutoff)
	if err != nil {
		return payments.PlanFacts{}, err
	}
	return paymentsPlanFacts(facts), nil
}

func paymentsPlanFacts(f accounting.PlanFacts) payments.PlanFacts {
	liabilities := make([]payments.PlanLiability, 0, len(f.Liabilities))
	for _, item := range f.Liabilities {
		liabilities = append(liabilities, payments.PlanLiability{
			LiabilityReference: item.LiabilityReference,
			Origin:             item.Origin,
			PlanReference:      item.PlanReference,
			DueDate:            item.DueDate,
			OpenByComponent:    item.OpenByComponent,
		})
	}
	holds := make([]payments.PlanHold, 0, len(f.Holds))
	for _, hold := range f.Holds {
		holds = append(holds, payments.PlanHold{
			HoldReference: hold.HoldReference, Source: hold.Source, Kind: hold.Kind,
			LiabilityReference: hold.LiabilityReference, StopsInterest: hold.StopsInterest,
			StopsPenalty: hold.StopsPenalty, StopsCollection: hold.StopsCollection,
			EffectiveFrom: hold.EffectiveFrom, EffectiveTo: hold.EffectiveTo,
		})
	}
	return payments.PlanFacts{
		AccountReference: f.AccountReference, RegistrationReference: f.RegistrationReference,
		TaxpayerReference: f.TaxpayerReference, TaxType: f.TaxType, Currency: f.Currency,
		Cutoff: f.Cutoff, Revision: f.Revision, ActivePlan: f.ActivePlan, Unpaid: f.Unpaid,
		NotYetDue: f.NotYetDue, PriorDefaults: f.PriorDefaults,
		Liabilities: liabilities, Holds: holds,
	}
}

// PlanInstalments returns the whole instalment list of one plan reference.
func (f *LedgerFacts) PlanInstalments(ctx context.Context,
	planReference string,
) ([]payments.PlanInstalmentFact, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	items, err := f.planFacts.PlanInstalments(ctx, planReference)
	if err != nil {
		return nil, err
	}
	return paymentsPlanInstalments(items), nil
}

// PlanPosition returns one plan reference's account facts, marker state and
// whole instalment list for adoption by Payments.
func (f *LedgerFacts) PlanPosition(ctx context.Context, planReference string) (payments.PlanPosition, error) {
	if err := ctx.Err(); err != nil {
		return payments.PlanPosition{}, err
	}
	position, err := f.planFacts.PlanPosition(ctx, planReference)
	if err != nil {
		return payments.PlanPosition{}, err
	}
	return paymentsPlanPosition(position), nil
}

func paymentsPlanPosition(p accounting.PlanPosition) payments.PlanPosition {
	return payments.PlanPosition{
		AccountReference:      p.AccountReference,
		RegistrationReference: p.RegistrationReference,
		TaxpayerReference:     p.TaxpayerReference,
		TaxType:               p.TaxType,
		Currency:              p.Currency,
		State:                 p.State,
		Instalments:           paymentsPlanInstalments(p.Instalments),
	}
}

// ActivePlanInstalments returns the whole instalment list of an account's
// active plan, empty when the account has no active plan.
func (f *LedgerFacts) ActivePlanInstalments(ctx context.Context, account string) ([]accounting.PlanInstalment, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return f.planFacts.ActivePlanInstalments(ctx, account)
}

// ReceiptTotals returns the count and sum of receipts and reversals for one
// source, bank account and range of value days.
func (f *LedgerFacts) ReceiptTotals(ctx context.Context, query payments.ReceiptQuery) (payments.ReceiptTotals, error) {
	if err := ctx.Err(); err != nil {
		return payments.ReceiptTotals{}, err
	}
	totals, err := f.receiptTotals.ReceiptTotals(ctx, accounting.ReceiptRange{
		Source: query.Source, BankAccount: query.BankAccount, FromOn: query.FromOn, ToOn: query.ToOn,
	})
	if err != nil {
		return payments.ReceiptTotals{}, err
	}
	return paymentsReceiptTotals(totals), nil
}

func paymentsReceiptTotals(t accounting.ReceiptTotals) payments.ReceiptTotals {
	return payments.ReceiptTotals{
		Source: t.Source, BankAccount: t.BankAccount, FromOn: t.FromOn, ToOn: t.ToOn,
		Currency: t.Currency,
		Received: payments.ReceiptTotal{Count: t.Received.Count, Sum: t.Received.Sum},
		Reversed: payments.ReceiptTotal{Count: t.Reversed.Count, Sum: t.Reversed.Sum},
	}
}

// ReceiptReferences returns one page of receipt and reversal evidence
// references for one value day.
func (f *LedgerFacts) ReceiptReferences(ctx context.Context,
	query payments.ReceiptDayQuery,
) (payments.ReceiptReferencePage, error) {
	if err := ctx.Err(); err != nil {
		return payments.ReceiptReferencePage{}, err
	}
	page, err := f.receiptReferences.ReceiptReferences(ctx, accounting.ReceiptDay{
		Source: query.Source, BankAccount: query.BankAccount, Day: query.Day,
		Cursor: query.Cursor, Limit: query.Limit,
	})
	if err != nil {
		return payments.ReceiptReferencePage{}, err
	}
	return paymentsReceiptReferences(page), nil
}

func paymentsReceiptReferences(page accounting.ReceiptReferencePage) payments.ReceiptReferencePage {
	references := make([]payments.ReceiptEvidenceReference, 0, len(page.References))
	for _, reference := range page.References {
		references = append(references, payments.ReceiptEvidenceReference{
			Kind: reference.Kind, Reference: reference.Reference,
		})
	}
	return payments.ReceiptReferencePage{References: references, NextCursor: page.NextCursor}
}

// OpenLiabilities returns one page of open liabilities with the fields the
// liability settlement event carries.
func (f *LedgerFacts) OpenLiabilities(ctx context.Context,
	cursor string, limit int,
) (payments.OpenLiabilityPage, error) {
	if err := ctx.Err(); err != nil {
		return payments.OpenLiabilityPage{}, err
	}
	page, err := f.openLiabilities.OpenLiabilities(ctx, cursor, limit)
	if err != nil {
		return payments.OpenLiabilityPage{}, err
	}
	return paymentsOpenLiabilityPage(page), nil
}

func paymentsOpenLiabilityPage(page accounting.OpenLiabilityPage) payments.OpenLiabilityPage {
	items := make([]payments.OpenLiability, 0, len(page.Liabilities))
	for _, item := range page.Liabilities {
		items = append(items, payments.OpenLiability{
			LiabilityReference: item.LiabilityReference, AccountReference: item.AccountReference,
			RegistrationReference: item.RegistrationReference, TaxType: item.TaxType,
			Currency: item.Currency, Origin: item.Origin, PeriodStart: item.PeriodStart,
			PeriodEnd: item.PeriodEnd, DueDate: item.DueDate, Settlement: item.Settlement,
			OpenByComponent: item.OpenByComponent, Revision: item.Revision,
		})
	}
	return payments.OpenLiabilityPage{Liabilities: items, NextCursor: page.NextCursor}
}

// BookedLines adapts a page of bank reports for payment matching.
func (f *LedgerFacts) BookedLines(ctx context.Context, account string, after int64) ([]payments.StatementLine, error) {
	page, err := f.lines.ReportedLines(ctx, account, after)
	if err != nil {
		return nil, err
	}
	lines := make([]payments.StatementLine, len(page))
	for i, line := range page {
		lines[i] = payments.StatementLine(line)
	}
	return lines, nil
}

// OldestLoadedLineAfter reports the load instant of the oldest reported bank
// line after the payment matching cursor for one account.
func (f *LedgerFacts) OldestLoadedLineAfter(ctx context.Context,
	bankAccount string, afterLineID int64,
) (time.Time, bool, error) {
	if err := ctx.Err(); err != nil {
		return time.Time{}, false, err
	}
	return f.lines.OldestLoadedLineAfter(ctx, bankAccount, afterLineID)
}
