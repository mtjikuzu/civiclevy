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
	// JournalLock returns whether an open root journal request holds the
	// taxpayer's lock and names the request holding it.
	JournalLock(ctx context.Context, taxpayer string) (JournalLock, error)
	// ReturnCredit returns the credit posted for one return version and
	// whether a verification hold stands on it.
	ReturnCredit(ctx context.Context, returnReference string, version int) (ReturnCredit, error)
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
	Credit                string `json:"credit"`
	ReservedCredit        string `json:"reserved_credit"`
	AvailableCredit       string `json:"available_credit"`
	NotYetDue             string `json:"not_yet_due"`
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
