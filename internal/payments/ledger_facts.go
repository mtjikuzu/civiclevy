package payments

import (
	"context"
	"time"
)

// LedgerFacts is Payments' read-only port over Accounting's published queries.
// A query error is returned to the caller and is never replaced with an empty
// answer.
type LedgerFacts interface {
	// RefundableBalance returns a taxpayer's accounts, collectable debt and
	// refundable net credit at one recording cutoff, including each account's
	// assessed tax posted but not yet due.
	RefundableBalance(ctx context.Context, taxpayer string, cutoff time.Time) (RefundableBalance, error)
	// ReservableCredit returns one account's unearmarked credit that a refund
	// reservation can take, split into lots free of a hold and lots under one.
	ReservableCredit(ctx context.Context, account string) (ReservableCredit, error)
	// RefundLedger returns what the ledger holds for one refund reference: its
	// reservation, set-offs and payable.
	RefundLedger(ctx context.Context, refundReference string) (RefundLedger, error)
	// JournalLock returns whether an open root journal request holds the
	// taxpayer's lock and names the request holding it.
	JournalLock(ctx context.Context, taxpayer string) (JournalLock, error)
	// ReturnCredit returns the credit posted for one return version and
	// whether a verification hold stands on it.
	ReturnCredit(ctx context.Context, returnReference string, version int) (ReturnCredit, error)
	// ReceiptTotals returns the count and sum of receipts and reversals for
	// one source, bank account and range of value days.
	ReceiptTotals(ctx context.Context, query ReceiptQuery) (ReceiptTotals, error)
	// ReceiptReferences returns one page of receipt and reversal evidence
	// references for one value day.
	ReceiptReferences(ctx context.Context, query ReceiptDayQuery) (ReceiptReferencePage, error)
	// PlanFacts returns one account's open liabilities, holds and active plan
	// at a recording cutoff.
	PlanFacts(ctx context.Context, account string, cutoff time.Time) (PlanFacts, error)
	// PlanInstalments returns the whole instalment list of one plan reference
	// with each instalment's current settlement state.
	PlanInstalments(ctx context.Context, planReference string) ([]PlanInstalmentFact, error)
	// WorkInFlight lists the open refund references, active plan markers and
	// outstanding problem reports held by the ledger for one instruction source.
	WorkInFlight(ctx context.Context, source string) ([]WorkInFlightItem, error)
	// OpenLiabilities returns one page of open liabilities with the fields
	// the liability settlement event carries.
	OpenLiabilities(ctx context.Context, cursor string, limit int) (OpenLiabilityPage, error)
	// ArrearsReport returns the latest complete arrears report with the
	// revenue its reporting period closed with.
	ArrearsReport(ctx context.Context) (ArrearsReport, error)
}

// ArrearsReport is the latest complete arrears report with the revenue of its
// reporting period by treasury code.
type ArrearsReport struct {
	Currency              string            `json:"currency"`
	Cutoff                time.Time         `json:"cutoff"`
	Period                string            `json:"period"`
	PeriodState           string            `json:"period_state"`
	Total                 string            `json:"total"`
	AgeBands              []ArrearsAgeBand  `json:"age_bands"`
	Stock                 []ArrearsStockRow `json:"stock"`
	RevenueByTreasuryCode map[string]string `json:"revenue_by_treasury_code,omitempty"`
}

// ArrearsAgeBand is one inclusive age band of the arrears report in days.
type ArrearsAgeBand struct {
	Code     string `json:"code"`
	FromDays int    `json:"from_days"`
	ToDays   *int   `json:"to_days,omitempty"`
}

// ArrearsStockRow is one category's arrears stock for a tax type and age band.
type ArrearsStockRow struct {
	TaxType  string `json:"tax_type"`
	AgeBand  string `json:"age_band"`
	Category string `json:"category"`
	Amount   string `json:"amount"`
}

// OpenLiability is one open liability at its account revision.
type OpenLiability struct {
	LiabilityReference    string            `json:"liability_reference"`
	AccountReference      string            `json:"account_reference"`
	RegistrationReference string            `json:"registration_reference"`
	TaxType               string            `json:"tax_type"`
	Currency              string            `json:"currency"`
	Origin                string            `json:"origin"`
	PeriodStart           string            `json:"period_start"`
	PeriodEnd             string            `json:"period_end"`
	DueDate               string            `json:"due_date"`
	Settlement            string            `json:"settlement"`
	OpenByComponent       map[string]string `json:"open_by_component"`
	Revision              int               `json:"revision"`
}

// OpenLiabilityPage is one page of open liabilities and the opaque cursor for
// the next page. NextCursor is empty on the last page.
type OpenLiabilityPage struct {
	Liabilities []OpenLiability `json:"liabilities"`
	NextCursor  string          `json:"next_cursor,omitempty"`
}

// PlanPosition is one plan reference's ledger facts and whole instalment
// list, used when Payments adopts a plan that the ledger already holds.
type PlanPosition struct {
	AccountReference      string               `json:"account_reference"`
	RegistrationReference string               `json:"registration_reference"`
	TaxpayerReference     string               `json:"taxpayer_reference"`
	TaxType               string               `json:"tax_type"`
	Currency              string               `json:"currency"`
	State                 string               `json:"state"`
	Instalments           []PlanInstalmentFact `json:"instalments"`
}

// PlanFacts is one account's position for a plan decision at a recording
// cutoff. NotYetDue is assessed tax posted but not yet effective, and
// PriorDefaults counts earlier plans that were unwound.
type PlanFacts struct {
	AccountReference      string          `json:"account_reference"`
	RegistrationReference string          `json:"registration_reference"`
	TaxpayerReference     string          `json:"taxpayer_reference"`
	TaxType               string          `json:"tax_type"`
	Currency              string          `json:"currency"`
	Cutoff                time.Time       `json:"cutoff"`
	Revision              int             `json:"revision"`
	ActivePlan            string          `json:"active_plan,omitempty"`
	Unpaid                bool            `json:"unpaid"`
	NotYetDue             string          `json:"not_yet_due"`
	PriorDefaults         int             `json:"prior_defaults"`
	Liabilities           []PlanLiability `json:"liabilities"`
	Holds                 []PlanHold      `json:"holds"`
}

// PlanLiability is one liability with an amount still open at the cutoff.
type PlanLiability struct {
	LiabilityReference string            `json:"liability_reference"`
	Origin             string            `json:"origin"`
	PlanReference      string            `json:"plan_reference,omitempty"`
	DueDate            string            `json:"due_date,omitempty"`
	OpenByComponent    map[string]string `json:"open_by_component"`
}

// PlanHold is a hold in force at the cutoff.
type PlanHold struct {
	HoldReference      string     `json:"hold_reference"`
	Source             string     `json:"source"`
	Kind               string     `json:"kind"`
	LiabilityReference string     `json:"liability_reference,omitempty"`
	StopsInterest      bool       `json:"stops_interest"`
	StopsPenalty       bool       `json:"stops_penalty"`
	StopsCollection    bool       `json:"stops_collection"`
	EffectiveFrom      time.Time  `json:"effective_from"`
	EffectiveTo        *time.Time `json:"effective_to,omitempty"`
}

// WorkInFlightItem is one open refund reference, active plan marker or
// outstanding problem report the ledger holds for an instruction source.
type WorkInFlightItem struct {
	Source    string `json:"source"`
	Kind      string `json:"kind"`
	Reference string `json:"reference"`
}

// RefundableBalance is a taxpayer's refundable position at one recording
// cutoff. CollectableDebt and RefundableNetCredit are totals across every
// account; NotYetDue is reported on each account.
type RefundableBalance struct {
	Taxpayer            string              `json:"taxpayer_reference"`
	Currency            string              `json:"currency"`
	Cutoff              time.Time           `json:"cutoff"`
	CollectableDebt     string              `json:"collectable_debt"`
	RefundableNetCredit string              `json:"refundable_net_credit"`
	Accounts            []RefundableAccount `json:"accounts"`
}

// RefundableAccount is one account's credit facts inside a taxpayer's
// refundable balance. NotYetDue is assessed tax posted but not yet due and
// not yet settled.
type RefundableAccount struct {
	AccountReference      string `json:"account_reference"`
	RegistrationReference string `json:"registration_reference"`
	TaxType               string `json:"tax_type"`
	Office                string `json:"office,omitempty"`
	Credit                string `json:"credit"`
	ReservedCredit        string `json:"reserved_credit"`
	AvailableCredit       string `json:"available_credit"`
	NotYetDue             string `json:"not_yet_due"`
}

// RefundLedger is what the ledger holds for one refund reference.
type RefundLedger struct {
	RefundReference       string                   `json:"refund_reference"`
	TaxpayerReference     string                   `json:"taxpayer_reference,omitempty"`
	AccountReference      string                   `json:"account_reference,omitempty"`
	RegistrationReference string                   `json:"registration_reference,omitempty"`
	TaxType               string                   `json:"tax_type,omitempty"`
	Currency              string                   `json:"currency,omitempty"`
	VoucherNumber         string                   `json:"voucher_number,omitempty"`
	Reservation           *RefundLedgerReservation `json:"reservation,omitempty"`
	SetOffs               []RefundLedgerSetOff     `json:"set_offs"`
	Payable               *RefundLedgerPayable     `json:"payable,omitempty"`
}

// RefundLedgerReservation is the credit reserved for a refund reference and
// the reserved credit lots behind it.
type RefundLedgerReservation struct {
	Amount  string               `json:"amount"`
	State   string               `json:"state"`
	Credits []RefundLedgerCredit `json:"credits,omitempty"`
}

// RefundLedgerCredit is one credit lot reserved for a refund reference. An
// assessment credit names the return version it was posted from.
type RefundLedgerCredit struct {
	CreditReference string `json:"credit_reference"`
	Amount          string `json:"amount"`
	ReturnReference string `json:"return_reference,omitempty"`
	Version         int    `json:"version,omitempty"`
}

// RefundLedgerSetOff is one liability the refund's set-off cleared and the
// amount applied across its components.
type RefundLedgerSetOff struct {
	LiabilityReference string `json:"liability_reference"`
	TaxType            string `json:"tax_type"`
	Amount             string `json:"amount"`
}

// RefundLedgerPayable is the payable raised for the residual, its delay
// interest and its settlement state.
type RefundLedgerPayable struct {
	Amount   string `json:"amount"`
	Interest string `json:"interest"`
	State    string `json:"state"`
}

// ReservableCredit is one account's credit a refund reservation can take,
// split into lots free of a hold and lots under a hold.
type ReservableCredit struct {
	AccountReference string                `json:"account_reference"`
	Currency         string                `json:"currency"`
	Reservable       string                `json:"reservable"`
	Free             string                `json:"free"`
	Held             string                `json:"held"`
	Credits          []ReservableCreditLot `json:"credits"`
}

// ReservableCreditLot is one unearmarked credit lot with a positive available
// balance. Held reports an active verification hold on that credit.
type ReservableCreditLot struct {
	CreditReference string `json:"credit_reference"`
	Amount          string `json:"amount"`
	Origin          string `json:"origin"`
	ReturnReference string `json:"return_reference,omitempty"`
	Version         int    `json:"version,omitempty"`
	Held            bool   `json:"held"`
}

// JournalLock is a taxpayer's current journal lock state. Request is empty
// when no open root request holds the lock.
type JournalLock struct {
	Taxpayer string `json:"taxpayer_reference"`
	Held     bool   `json:"journal_lock_held"`
	Request  string `json:"journal_lock_request,omitempty"`
}

// ReturnCredit is the credit posted for one return version. Held reports an
// active verification hold on that credit.
type ReturnCredit struct {
	ReturnReference string `json:"return_reference"`
	Version         int    `json:"version"`
	CreditReference string `json:"credit_reference"`
	Held            bool   `json:"held"`
}

// ReceiptQuery asks for receipt and reversal totals of one source and bank
// account over the inclusive value day range FromOn to ToOn.
type ReceiptQuery struct {
	Source      string `json:"source"`
	BankAccount string `json:"bank_account"`
	FromOn      string `json:"from_on"`
	ToOn        string `json:"to_on"`
}

// ReceiptDayQuery asks for one page of receipt evidence references for one
// source, bank account and value day.
type ReceiptDayQuery struct {
	Source      string `json:"source"`
	BankAccount string `json:"bank_account"`
	Day         string `json:"day"`
	Cursor      string `json:"cursor,omitempty"`
	Limit       int    `json:"limit"`
}

// ReceiptTotal is the count and sum of one side of receipt evidence.
type ReceiptTotal struct {
	Count int    `json:"count"`
	Sum   string `json:"sum"`
}

// ReceiptTotals reports the count and sum of received receipts and of their
// reversals for one source, bank account and range of value days.
type ReceiptTotals struct {
	Source      string       `json:"source"`
	BankAccount string       `json:"bank_account"`
	FromOn      string       `json:"from_on"`
	ToOn        string       `json:"to_on"`
	Currency    string       `json:"currency"`
	Received    ReceiptTotal `json:"received"`
	Reversed    ReceiptTotal `json:"reversed"`
}

// Kinds of receipt evidence reference.
const (
	ReceiptEvidenceKindReceipt  = "receipt"
	ReceiptEvidenceKindReversal = "reversal"
)

// ReceiptEvidenceReference is one receipt or reversal evidence reference on
// the ledger. Reference is the source's business reference for the evidence,
// such as the payment reference.
type ReceiptEvidenceReference struct {
	Kind      string `json:"kind"`
	Reference string `json:"reference"`
}

// ReceiptReferencePage is one page of receipt evidence references and the
// opaque cursor for the next page. NextCursor is empty on the last page.
type ReceiptReferencePage struct {
	References []ReceiptEvidenceReference `json:"references"`
	NextCursor string                     `json:"next_cursor,omitempty"`
}
