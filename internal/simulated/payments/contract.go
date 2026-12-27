// Package payments sends simulated evidence and instructions through a durable
// outbox. It never captures money or writes to Accounting.
package payments

import (
	"bytes"
	"encoding/json"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

// Payments publishes these CloudEvents identifiers and payload schema.
const (
	SourceName           = "payments"
	Source               = paymentcontract.Source
	ActionPaymentCleared = "payment_cleared"
	PaymentClearedType   = paymentcontract.TypePrefix + ActionPaymentCleared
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
	SettledAmount    *string `json:"settled_amount,omitempty"`
	Currency         string  `json:"currency"`
	ValueDate        string  `json:"value_date"`
	Channel          string  `json:"channel"`
	BankAccount      string  `json:"bank_account"`
	PayerText        string  `json:"payer_text,omitempty"`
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
	normalise := func(pointer, input string) string {
		_, minor, err := domain.ParseMoneyInput(input, scale)
		if err != nil || minor <= 0 {
			issues = append(issues, api.FieldError{Pointer: pointer, Reason: "amount_scale_invalid", Detail: "Supply a positive decimal within the pack scale."})
			return ""
		}
		amount, _ := domain.NewMoney(in.Currency, scale, minor)
		return amount.String()
	}
	in.Amount = normalise("/amount", in.Amount)
	if in.SettledAmount != nil {
		settled := normalise("/settled_amount", *in.SettledAmount)
		in.SettledAmount = &settled
	}
	if len(issues) > 0 {
		return PaymentCleared{}, issues
	}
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

// Outgoing carries the fields selected by the simulator before the outbox
// assigns a delivery identity, sequence and recording instant.
type Outgoing struct {
	EventType, Subject string
	Payload            any
}

// BuildMessage decodes only the fields allowed for the requested action.
func BuildMessage(raw []byte, scale int) (Outgoing, []api.FieldError, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return Outgoing{}, nil, api.ErrBadJSON
	}
	var action string
	if name, ok := fields["message"]; ok {
		if err := json.Unmarshal(name, &action); err != nil {
			return Outgoing{}, nil, api.ErrBadJSON
		}
	}
	if def, ok := paymentcontract.Instructions()[action]; ok {
		delete(fields, "message")
		return buildInstruction(action, def, fields, scale)
	}
	var request Message
	if err := decodeStrict(raw, &request); err != nil {
		return Outgoing{}, nil, err
	}
	p, issues := BuildPaymentCleared(request, scale)
	return Outgoing{PaymentClearedType, p.subject(), p}, issues, nil
}

func buildInstruction(action string, def paymentcontract.Definition, fields map[string]json.RawMessage, scale int) (Outgoing, []api.FieldError, error) {
	for name, value := range fields {
		if strings.EqualFold(name, "schema_id") || strings.EqualFold(name, "schema_version") || string(value) == "null" {
			return Outgoing{}, nil, api.ErrBadJSON
		}
	}
	body, err := json.Marshal(fields)
	if err != nil {
		return Outgoing{}, nil, err
	}
	in := def.New()
	if err := decodeStrict(body, in); err != nil {
		return Outgoing{}, nil, err
	}
	var issues []api.FieldError
	for _, issue := range paymentcontract.Normalise(in, scale) {
		issues = append(issues, api.FieldError{Pointer: issue.Pointer, Reason: issue.Reason, Detail: "Invalid Payments instruction field."})
	}
	if len(issues) > 0 {
		return Outgoing{}, issues, nil
	}
	*in.Marker() = domain.VersionOne(def.Schema)
	return Outgoing{paymentcontract.TypePrefix + action, in.Subject(), in}, nil, nil
}

func decodeStrict(raw []byte, dst any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return api.ErrBadJSON
	}
	return nil
}
