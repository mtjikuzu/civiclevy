package payments

import (
	"encoding/json"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

// Payments publishes these CloudEvents identifiers and payload schema.
const (
	SourceName                  = "payments"
	Source                      = paymentcontract.Source
	ActionPaymentCleared        = paymentcontract.ActionPaymentCleared
	PaymentClearedType          = paymentcontract.PaymentClearedType
	SchemaPaymentCleared        = paymentcontract.SchemaPaymentCleared
	PayoutAccountRequiredAction = "payout_account_required"
	PayoutAccountRequiredType   = paymentcontract.TypePrefix + PayoutAccountRequiredAction
	SchemaPayoutAccountRequired = "PayoutAccountRequired"
	PaymentReceiptedAction      = "payment_receipted"
	PaymentReceiptedType        = paymentcontract.TypePrefix + PaymentReceiptedAction
	SchemaPaymentReceipted      = "PaymentReceipted"
	PayoutAccountChangedAction  = "payout_account_changed"
	PayoutAccountChangedType    = paymentcontract.TypePrefix + PayoutAccountChangedAction
	SchemaPayoutAccountChanged  = "PayoutAccountChanged"
	PaymentReturnNotifiedAction = "payment_return_notified"
	PaymentReturnNotifiedType   = paymentcontract.TypePrefix + PaymentReturnNotifiedAction
	SchemaPaymentReturnNotified = "PaymentReturnNotified"
	ChequeDishonouredAction     = "cheque_dishonoured"
	ChequeDishonouredType       = paymentcontract.TypePrefix + ChequeDishonouredAction
	SchemaChequeDishonoured     = "ChequeDishonoured"
	RefundSettledNotifiedAction = "refund_settled_notified"
	RefundSettledNotifiedType   = paymentcontract.TypePrefix + RefundSettledNotifiedAction
	SchemaRefundSettledNotified = "RefundSettledNotified"
)

// OutboxSchemas returns the schema ID for each action published by Payments.
// The shared contract owns cleared payments and instructions to Accounting.
func OutboxSchemas() map[string]string {
	schemas := map[string]string{
		ActionPaymentCleared:         SchemaPaymentCleared,
		ChequeDishonouredAction:      SchemaChequeDishonoured,
		PaymentOrderIssuedAction:     SchemaPaymentOrderIssued,
		PaymentReceiptedAction:       SchemaPaymentReceipted,
		PaymentReturnNotifiedAction:  SchemaPaymentReturnNotified,
		PayoutAccountChangedAction:   SchemaPayoutAccountChanged,
		PayoutAccountRequiredAction:  SchemaPayoutAccountRequired,
		PlanApprovedAction:           SchemaPlanApproved,
		PlanCompletedAction:          SchemaPlanCompleted,
		PlanDefaultedAction:          SchemaPlanDefaulted,
		PlanInGraceAction:            SchemaPlanInGrace,
		PlanInstalmentReminderAction: SchemaPlanInstalmentReminder,
		PlanReducedAction:            SchemaPlanReduced,
		PlanRejectedAction:           SchemaPlanRejected,
		RefundAuditReferredAction:    SchemaRefundAuditReferred,
		RefundAuditSampledAction:     SchemaRefundAuditSampled,
		RefundClaimDecidedAction:     SchemaRefundClaimDecided,
		RefundReturnedNotifiedAction: SchemaRefundReturnedNotified,
		RefundSetOffNotifiedAction:   SchemaRefundSetOffNotified,
		RefundSettledNotifiedAction:  SchemaRefundSettledNotified,
		TouristClaimIssuedAction:     SchemaTouristClaimIssued,
		TouristClaimPaidAction:       SchemaTouristClaimPaid,
	}
	for action, def := range paymentcontract.Instructions() {
		schemas[action] = def.Schema
	}
	return schemas
}

// PayoutAccountRequired asks the owner to register a verified refund destination.
type PayoutAccountRequired struct {
	SchemaID          string `json:"schema_id"`
	SchemaVersion     int    `json:"schema_version"`
	AccountReference  string `json:"account_reference"`
	TaxpayerReference string `json:"taxpayer_reference"`
}

// PayoutAccountChanged pins the registry contact cutoff without exposing contact or bank details.
type PayoutAccountChanged struct {
	SchemaID          string    `json:"schema_id"`
	SchemaVersion     int       `json:"schema_version"`
	AccountReference  string    `json:"account_reference"`
	TaxpayerReference string    `json:"taxpayer_reference"`
	RegisteredAt      time.Time `json:"registered_at"`
}

// PaymentReceipted announces one receipt issued to a taxpayer.
type PaymentReceipted struct {
	SchemaID              string `json:"schema_id"`
	SchemaVersion         int    `json:"schema_version"`
	ReceiptReference      string `json:"receipt_reference"`
	PaymentReference      string `json:"payment_reference,omitempty"`
	TaxpayerReference     string `json:"taxpayer_reference"`
	RegistrationReference string `json:"registration_reference,omitempty"`
	AccountReference      string `json:"account_reference,omitempty"`
	Amount                string `json:"amount,omitempty"`
	Currency              string `json:"currency,omitempty"`
	ValueDate             string `json:"value_date,omitempty"`
	VerificationURL       string `json:"verification_url,omitempty"`
	RecipientCipher       string `json:"recipient_cipher,omitempty"`
}

// Subject orders receipt notices by receipt reference.
func (p PaymentReceipted) Subject() string { return p.ReceiptReference }

// PaymentReturnNotified announces that every part of a cleared payment was
// reversed after its returned entry and problem reports were verified.
type PaymentReturnNotified struct {
	SchemaID              string `json:"schema_id"`
	SchemaVersion         int    `json:"schema_version"`
	PaymentReference      string `json:"payment_reference"`
	Class                 string `json:"class"`
	SourceParty           string `json:"source_party"`
	TaxpayerReference     string `json:"taxpayer_reference,omitempty"`
	RegistrationReference string `json:"registration_reference,omitempty"`
	AccountReference      string `json:"account_reference,omitempty"`
}

// Subject orders return notices by payment reference.
func (p PaymentReturnNotified) Subject() string { return p.PaymentReference }

// RefundSettledNotified reconciles one paid refund claim: the approved amount
// less each set-off plus credited interest equals the amount paid.
type RefundSettledNotified struct {
	domain.PayloadSchema
	ClaimReference    string                            `json:"claim_reference"`
	TaxpayerReference string                            `json:"taxpayer_reference"`
	RefundReference   string                            `json:"refund_reference"`
	ApprovedAmount    string                            `json:"approved_amount"`
	SetOffs           []paymentcontract.LiabilityAmount `json:"set_offs"`
	AgencyOffsets     []AgencyOffset                    `json:"agency_offsets,omitempty"`
	Interest          string                            `json:"interest"`
	AmountPaid        string                            `json:"amount_paid"`
}

// Subject orders settlement notices by claim reference.
func (p RefundSettledNotified) Subject() string { return p.ClaimReference }

// ChequeDishonoured announces that a bank returned a cheque unpaid with a pack reason.
type ChequeDishonoured struct {
	SchemaID         string `json:"schema_id"`
	SchemaVersion    int    `json:"schema_version"`
	ChequeReference  string `json:"cheque_reference"`
	PaymentReference string `json:"payment_reference"`
	Reason           string `json:"reason"`
}

// Subject orders dishonour notices by cheque reference.
func (p ChequeDishonoured) Subject() string { return p.ChequeReference }

// Target identifies an account or gives more specific allocation instructions.
type Target = paymentcontract.Target

// Evidence is supplied by the caller. The sender owns the schema and envelope.
type Evidence = paymentcontract.Evidence

// Message is the service request to send a cleared-payment event.
type Message = paymentcontract.Message

// PaymentCleared is the versioned payload sent to Accounting.
type PaymentCleared = paymentcontract.PaymentCleared

// Outgoing carries a validated payload before enqueue.
type Outgoing = paymentcontract.Outgoing

// Event is the stored Payments envelope.
type Event struct {
	SpecVersion string          `json:"specversion"`
	ID          string          `json:"id"`
	Source      string          `json:"source"`
	Type        string          `json:"type"`
	Subject     string          `json:"subject"`
	Time        time.Time       `json:"time"`
	Sequence    int             `json:"sequence"`
	Data        json.RawMessage `json:"data"`
}

// BuildPaymentCleared preserves the value date and renders money at pack scale.
func BuildPaymentCleared(in Message, scale int) (PaymentCleared, []api.FieldError) {
	return paymentcontract.BuildPaymentCleared(in, scale)
}

// BuildMessage decodes only the fields allowed for the requested action.
func BuildMessage(raw []byte, scale int) (Outgoing, []api.FieldError, error) {
	return paymentcontract.BuildMessage(raw, scale)
}
