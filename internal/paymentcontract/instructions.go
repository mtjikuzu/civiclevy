// Package paymentcontract defines the versioned wire values shared by the
// Payments simulator and Accounting. It contains no posting or approval rules.
package paymentcontract

import (
	"fmt"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Every instruction in the register has this single CloudEvents source.
const (
	Source     = "urn:civiclevy:payments"
	TypePrefix = "io.civiclevy.payments."
	// PurposeAdvance names a cleared payment earmarked for a tax period.
	PurposeAdvance = "advance"
	// PurposeNonTax names a cleared non-tax revenue receipt identified by a revenue code.
	PurposeNonTax = "non_tax"
	// RefundInterestAction names the refund interest instruction.
	RefundInterestAction = "refund_interest_due"
	// RefundInterestSchema identifies the refund interest payload.
	RefundInterestSchema = "RefundInterestDue"
	// VerificationDepositAction names the paid verification deposit instruction.
	VerificationDepositAction = "verification_deposit_paid"
	// VerificationDepositSchema identifies the verification deposit payload.
	VerificationDepositSchema = "VerificationDepositPaid"
	TouristReversalAction     = "tourist_refund_reversed"
	TouristReversalSchema     = "TouristRefundReversed"
	DepositReversalAction     = "verification_deposit_reversed"
	DepositReversalSchema     = "VerificationDepositReversed"
	// RefundAgencyOffsetAction names the agency offset instruction.
	RefundAgencyOffsetAction = "refund_agency_offset"
)

// Definition identifies the schema and allocates an empty destination for decoding.
type Definition struct {
	Schema string
	New    func() Instruction
}

// Instructions registers the Payments instructions. The three
// reference-only instructions share a shape but have distinct schema IDs.
func Instructions() map[string]Definition {
	return map[string]Definition{
		"refund_reservation_requested": {"RefundReservationRequested", func() Instruction { return &RefundReservationRequested{} }},
		"refund_reservation_reduced":   {"RefundReservationReduced", func() Instruction { return &RefundReservationReduced{} }},
		"refund_hold_released":         {"RefundHoldReleased", func() Instruction { return &RefundHoldReleased{} }},
		"refund_cancelled":             {"RefundCancelled", func() Instruction { return &Refund{} }},
		"refund_approved":              {"RefundApproved", func() Instruction { return &RefundAmount{} }},
		"refund_disbursed":             {"RefundDisbursed", func() Instruction { return &RefundDisbursed{} }},
		RefundAgencyOffsetAction:       {"RefundAgencyOffset", func() Instruction { return &RefundAgencyOffset{} }},
		"refund_failed":                {"RefundFailed", func() Instruction { return &Refund{} }},
		"refund_recalled":              {"RefundRecalled", func() Instruction { return &Refund{} }},
		RefundInterestAction:           {RefundInterestSchema, func() Instruction { return &RefundInterestDue{} }},
		"tourist_refund_paid":          {"TouristRefundPaid", func() Instruction { return &TouristRefundPaid{} }},
		TouristReversalAction:          {TouristReversalSchema, func() Instruction { return &PayoutReversal{} }},
		DepositReversalAction:          {DepositReversalSchema, func() Instruction { return &PayoutReversal{} }},
		VerificationDepositAction:      {VerificationDepositSchema, func() Instruction { return &VerificationDepositPaid{} }},
		ActionPaymentProblemReported:   {SchemaPaymentProblemReported, func() Instruction { return &PaymentProblemReported{} }},
		"plan_activated":               {"PlanActivated", func() Instruction { return &PlanActivated{} }},
		"plan_terminated":              {"PlanTerminated", func() Instruction { return &PlanTerminated{} }},
	}
}

type header struct {
	domain.PayloadSchema
}

func (h *header) Marker() *domain.PayloadSchema { return &h.PayloadSchema }

// Instruction is ordered by the business reference.
type Instruction interface {
	Subject() string
	Marker() *domain.PayloadSchema
	validate(*validator)
}

// RefundHoldReleased identifies the credit cleared for refund reservation.
type RefundHoldReleased struct {
	header
	CreditReference string `json:"credit_reference"`
}

// Subject orders releases by credit reference.
func (p RefundHoldReleased) Subject() string { return p.CreditReference }
func (p RefundHoldReleased) validate(v *validator) {
	v.required("/credit_reference", p.CreditReference)
}

// Refund identifies a cancellation, failed payout or recall.
type Refund struct {
	header
	RefundReference string `json:"refund_reference"`
}

// Subject orders delivery by refund reference.
func (p Refund) Subject() string       { return p.RefundReference }
func (p Refund) validate(v *validator) { v.required("/refund_reference", p.RefundReference) }

// RefundAmount carries an approval or the amount of a reservation or disbursement.
type RefundAmount struct {
	Refund
	Amount string `json:"amount"`
}

func (p *RefundAmount) validate(v *validator) {
	p.Refund.validate(v)
	v.money(amountPath, &p.Amount, false)
}

// RefundReservationRequested identifies the account providing the credit.
type RefundReservationRequested struct {
	RefundAmount
	AccountReference string `json:"account_reference"`
}

func (p *RefundReservationRequested) validate(v *validator) {
	p.RefundAmount.validate(v)
	v.required("/account_reference", p.AccountReference)
}

// RefundReservationReduced asks to shrink a reservation to a new amount.
// A zero amount is a wire-valid reduction that the ledger refuses.
type RefundReservationReduced struct {
	RefundAmount
}

func (p *RefundReservationReduced) validate(v *validator) {
	p.Refund.validate(v)
	v.money(amountPath, &p.Amount, true)
}

// RefundDisbursed reports the amount paid and the bank account used.
type RefundDisbursed struct {
	RefundAmount
	BankAccount string `json:"bank_account"`
}

func (p *RefundDisbursed) validate(v *validator) {
	p.RefundAmount.validate(v)
	v.required(bankAccountPath, p.BankAccount)
}

// RefundAgencyOffset moves part of a refund payable to another agency's claim.
type RefundAgencyOffset struct {
	Refund
	AgencyCode           string `json:"agency_code"`
	AgencyClaimReference string `json:"agency_claim_reference"`
	Amount               string `json:"amount"`
}

func (p *RefundAgencyOffset) validate(v *validator) {
	p.Refund.validate(v)
	v.required("/agency_code", p.AgencyCode)
	v.required("/agency_claim_reference", p.AgencyClaimReference)
	v.money(amountPath, &p.Amount, false)
}

// RefundInterestDue reports the cumulative days of delay for a refund.
type RefundInterestDue struct {
	Refund
	DaysOfDelay int `json:"days_of_delay"`
}

func (p *RefundInterestDue) validate(v *validator) {
	p.Refund.validate(v)
	v.positive("/days_of_delay", p.DaysOfDelay)
}

// TouristRefundPaid identifies the paid claim independently of taxpayer accounts.
type TouristRefundPaid struct {
	header
	Attempt        int    `json:"attempt,omitempty"`
	ClaimReference string `json:"claim_reference"`
	Amount         string `json:"amount"`
	BankAccount    string `json:"bank_account"`
}

// TouristPaymentReference keeps existing keys stable and separates explicit retries.
func TouristPaymentReference(claim string, attempt int) string {
	if attempt < 2 {
		return claim
	}
	return fmt.Sprintf("%s:%d", claim, attempt)
}

// PayoutReversal identifies the original payment and expected amount.
type PayoutReversal struct {
	header
	PaymentReference string `json:"payment_reference"`
	Amount           string `json:"amount"`
}

// Subject orders reversals by the original payment reference.
func (p PayoutReversal) Subject() string { return p.PaymentReference }
func (p *PayoutReversal) validate(v *validator) {
	v.required("/payment_reference", p.PaymentReference)
	v.money(amountPath, &p.Amount, false)
}

// Subject orders delivery by claim reference.
func (p TouristRefundPaid) Subject() string { return p.ClaimReference }
func (p *TouristRefundPaid) validate(v *validator) {
	if p.Attempt != 0 {
		v.positive("/attempt", p.Attempt)
	}
	v.required("/claim_reference", p.ClaimReference)
	v.money(amountPath, &p.Amount, false)
	v.required(bankAccountPath, p.BankAccount)
}

// VerificationDepositPaid reports one small deposit paid to verify a payout account.
type VerificationDepositPaid struct {
	header
	DepositReference string `json:"deposit_reference"`
	Amount           string `json:"amount"`
	BankAccount      string `json:"bank_account"`
}

// Subject orders delivery by deposit reference.
func (p VerificationDepositPaid) Subject() string { return p.DepositReference }
func (p *VerificationDepositPaid) validate(v *validator) {
	v.required("/deposit_reference", p.DepositReference)
	v.money(amountPath, &p.Amount, false)
	v.required(bankAccountPath, p.BankAccount)
}

// PlanActivated lists the covered liabilities and the instalment schedule.
type PlanActivated struct {
	header
	PlanReference      string            `json:"plan_reference"`
	AccountReference   string            `json:"account_reference"`
	CoveredLiabilities []LiabilityAmount `json:"covered_liabilities"`
	Instalments        []Instalment      `json:"instalments"`
}

// LiabilityAmount identifies a debt and the amount covered or set off.
type LiabilityAmount struct {
	LiabilityReference string `json:"liability_reference"`
	Amount             string `json:"amount"`
}

// Instalment separates scheduled capital and interest.
type Instalment struct {
	Number   int    `json:"number"`
	DueDate  string `json:"due_date"`
	Capital  string `json:"capital"`
	Interest string `json:"interest"`
}

// Subject orders delivery by plan reference.
func (p PlanActivated) Subject() string { return p.PlanReference }
func (p *PlanActivated) validate(v *validator) {
	v.required("/plan_reference", p.PlanReference)
	v.required("/account_reference", p.AccountReference)
	v.positive("/covered_liabilities", len(p.CoveredLiabilities))
	for i := range p.CoveredLiabilities {
		line := &p.CoveredLiabilities[i]
		path := fmt.Sprintf("/covered_liabilities/%d", i)
		v.required(path+"/liability_reference", line.LiabilityReference)
		v.money(path+amountPath, &line.Amount, false)
	}
	v.positive("/instalments", len(p.Instalments))
	for i := range p.Instalments {
		line := &p.Instalments[i]
		path := fmt.Sprintf("/instalments/%d", i)
		v.positive(path+"/number", line.Number)
		if _, err := time.Parse(time.DateOnly, line.DueDate); err != nil {
			v.issue(path+"/due_date", "date_invalid")
		}
		v.money(path+"/capital", &line.Capital, false)
		v.money(path+"/interest", &line.Interest, true)
	}
}

// PlanTerminated can include a penalty in addition to the plan reference.
type PlanTerminated struct {
	header
	PlanReference string  `json:"plan_reference"`
	Penalty       *string `json:"penalty,omitempty"`
}

// Subject orders delivery by plan reference.
func (p PlanTerminated) Subject() string { return p.PlanReference }
func (p *PlanTerminated) validate(v *validator) {
	v.required("/plan_reference", p.PlanReference)
	if p.Penalty != nil {
		v.money("/penalty", p.Penalty, true)
	}
}

// Issue identifies an invalid instruction field by JSON Pointer.
type Issue struct {
	Pointer, Reason string
}

const (
	amountPath      = "/amount"
	bankAccountPath = "/bank_account"
)

type validator struct {
	scale  *int
	issues []Issue
}

// Normalise validates sender input and renders decimal strings at pack scale.
func Normalise(in Instruction, scale int) []Issue {
	v := validator{scale: &scale}
	in.validate(&v)
	return v.issues
}

// Valid checks wire values without applying a receiver's local pack.
func Valid(in Instruction) bool {
	var v validator
	in.validate(&v)
	return len(v.issues) == 0
}

func (v *validator) issue(path, reason string) {
	v.issues = append(v.issues, Issue{path, reason})
}

func (v *validator) required(path, value string) {
	if strings.TrimSpace(value) == "" {
		v.issue(path, "required")
	}
}

func (v *validator) positive(path string, value int) {
	if value < 1 {
		v.issue(path, "positive_required")
	}
}

func (v *validator) money(path string, amount *string, allowZero bool) {
	const invalid = "amount_scale_invalid"
	if v.scale == nil {
		value, err := domain.ParseDecimal(*amount, 9)
		if err != nil || (!allowZero && value.IsZero()) {
			v.issue(path, invalid)
		}
		return
	}
	scale := *v.scale
	_, minor, err := domain.ParseMoneyInput(*amount, scale)
	if err != nil || (!allowZero && minor == 0) {
		v.issue(path, invalid)
		return
	}
	whole, fraction, _ := strings.Cut(*amount, ".")
	*amount = whole
	if scale > 0 {
		*amount += "." + fraction + strings.Repeat("0", scale-len(fraction))
	}
}
