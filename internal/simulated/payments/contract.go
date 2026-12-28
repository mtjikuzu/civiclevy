// Package payments sends simulated evidence and instructions through a durable
// outbox. It never captures money or writes to Accounting.
package payments

import (
	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	"github.com/mtjikuzu/civiclevy/internal/simulated/sender"
)

// Event is the stored Payments envelope.
type Event = sender.Event

// Outgoing carries a validated payload before enqueue.
type Outgoing = sender.Outgoing

// Payments publishes these CloudEvents identifiers and payload schema.
const (
	SourceName           = "payments"
	Source               = paymentcontract.Source
	ActionPaymentCleared = paymentcontract.ActionPaymentCleared
	PaymentClearedType   = paymentcontract.PaymentClearedType
	SchemaPaymentCleared = paymentcontract.SchemaPaymentCleared
)

// Target identifies an account or gives more specific allocation instructions.
type Target = paymentcontract.Target

// Evidence is supplied by the caller. The sender owns the schema and envelope.
type Evidence = paymentcontract.Evidence

// Message is the service request to send a cleared-payment event.
type Message = paymentcontract.Message

// PaymentCleared is the versioned payload sent to Accounting.
type PaymentCleared paymentcontract.PaymentCleared

// BuildPaymentCleared preserves the value date and renders money at pack scale.
func BuildPaymentCleared(in Message, scale int) (PaymentCleared, []api.FieldError) {
	payment, issues := paymentcontract.BuildPaymentCleared(in, scale)
	return PaymentCleared(payment), issues
}

// BuildMessage decodes only the fields allowed for the requested action.
func BuildMessage(raw []byte, scale int) (Outgoing, []api.FieldError, error) {
	out, issues, err := paymentcontract.BuildMessage(raw, scale)
	if payment, ok := out.Payload.(paymentcontract.PaymentCleared); ok {
		out.Payload = PaymentCleared(payment)
	}
	return Outgoing{EventType: out.EventType, Subject: out.Subject, Payload: out.Payload}, issues, err
}
