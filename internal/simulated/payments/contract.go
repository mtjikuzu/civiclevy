// Package payments sends simulated cleared-payment evidence through a durable
// outbox. It never captures money or writes to Accounting.
package payments

import (
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Payments publishes these CloudEvents identifiers and payload schema.
const (
	SourceName           = "payments"
	Source               = "urn:civiclevy:payments"
	ActionPaymentCleared = "payment_cleared"
	PaymentClearedType   = "io.civiclevy.payments." + ActionPaymentCleared
	SchemaPaymentCleared = "PaymentCleared"
)

// Target identifies an account or gives more specific allocation instructions.
type Target struct {
	RegistrationReference string `json:"registration_reference,omitempty"`
	TaxType               string `json:"tax_type,omitempty"`
	LiabilityReference    string `json:"liability_reference,omitempty"`
	PlanReference         string `json:"plan_reference,omitempty"`
	Purpose               string `json:"purpose,omitempty"`
}

// Evidence is supplied by the caller. The sender owns the schema and envelope.
type Evidence struct {
	PaymentReference string  `json:"payment_reference"`
	Amount           string  `json:"amount"`
	Currency         string  `json:"currency"`
	ValueDate        string  `json:"value_date"`
	Channel          string  `json:"channel"`
	BankAccount      string  `json:"bank_account"`
	Target           *Target `json:"target,omitempty"`
}

// Message is the service request to send a simulated event.
type Message struct {
	Message string `json:"message"`
	Evidence
}

// PaymentCleared is the versioned payload sent to Accounting.
type PaymentCleared struct {
	domain.PayloadSchema
	Evidence
}

// BuildPaymentCleared preserves the value date and renders money at pack scale.
func BuildPaymentCleared(in Message, scale int) (PaymentCleared, []api.FieldError) {
	if in.Message != ActionPaymentCleared {
		return PaymentCleared{}, []api.FieldError{{Pointer: "/message", Reason: "message_unknown", Detail: "Unknown Payments message."}}
	}
	var issues []api.FieldError
	required := func(pointer, value string) {
		if strings.TrimSpace(value) == "" {
			issues = append(issues, api.FieldError{Pointer: pointer, Reason: "required", Detail: "A value is required."})
		}
	}
	required("/payment_reference", in.PaymentReference)
	required("/currency", in.Currency)
	required("/channel", in.Channel)
	required("/bank_account", in.BankAccount)
	if _, err := time.Parse(time.DateOnly, in.ValueDate); err != nil {
		issues = append(issues, api.FieldError{Pointer: "/value_date", Reason: "date_invalid", Detail: "Supply a valid calendar date."})
	}
	if in.Target != nil && !in.Target.valid() {
		issues = append(issues, api.FieldError{Pointer: "/target", Reason: "target_invalid", Detail: "Supply a registration and tax type, liability, plan or purpose."})
	}
	_, minor, err := domain.ParseMoneyInput(in.Amount, scale)
	if err != nil || minor <= 0 {
		issues = append(issues, api.FieldError{Pointer: "/amount", Reason: "amount_scale_invalid", Detail: "Supply a positive decimal within the pack scale."})
	}
	if len(issues) > 0 {
		return PaymentCleared{}, issues
	}
	amount, _ := domain.NewMoney(in.Currency, scale, minor)
	in.Amount = amount.String()
	return PaymentCleared{PayloadSchema: domain.VersionOne(SchemaPaymentCleared), Evidence: in.Evidence}, nil
}

func (t Target) valid() bool {
	if (t.RegistrationReference == "") != (t.TaxType == "") || t == (Target{}) {
		return false
	}
	for _, field := range []string{t.RegistrationReference, t.TaxType, t.LiabilityReference, t.PlanReference, t.Purpose} {
		if field != "" && strings.TrimSpace(field) == "" {
			return false
		}
	}
	return true
}

func (p PaymentCleared) subject() string {
	if p.Target != nil && p.Target.RegistrationReference != "" {
		return p.Target.RegistrationReference
	}
	return p.PaymentReference
}
