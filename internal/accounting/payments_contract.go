package accounting

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

// Versioned schema names for settlement evidence and refusals.
const (
	SchemaPaymentCleared     = "PaymentCleared"
	SchemaInstructionRefused = "InstructionRefused"
)

// PaymentCleared is Accounting's view of settlement evidence. A payment can
// arrive without a known account or allocation instructions.
type PaymentCleared struct {
	SchemaID         string         `json:"schema_id"`
	SchemaVersion    int            `json:"schema_version"`
	PaymentReference string         `json:"payment_reference"`
	Amount           string         `json:"amount"`
	SettledAmount    *string        `json:"settled_amount,omitempty"`
	Currency         string         `json:"currency"`
	ValueDate        string         `json:"value_date"`
	Channel          string         `json:"channel"`
	BankAccount      string         `json:"bank_account"`
	PayerText        string         `json:"payer_text,omitempty"`
	Target           *PaymentTarget `json:"target,omitempty"`
}

// PaymentTarget carries the sender's allocation instructions when known.
type PaymentTarget struct {
	RegistrationReference string `json:"registration_reference,omitempty"`
	TaxType               string `json:"tax_type,omitempty"`
	LiabilityReference    string `json:"liability_reference,omitempty"`
	PlanReference         string `json:"plan_reference,omitempty"`
	Purpose               string `json:"purpose,omitempty"`
}

// ReadPaymentCleared checks the wire contract only. Currency, pack precision
// and the existence of any target are decisions for receipt intake.
func ReadPaymentCleared(raw []byte) (PaymentCleared, error) {
	var marker domain.PayloadSchema
	if err := json.Unmarshal(raw, &marker); err != nil || marker.SchemaID == "" {
		return PaymentCleared{}, domain.ErrMalformedPayload
	}
	if err := marker.CheckSchema(SchemaPaymentCleared); err != nil {
		return PaymentCleared{}, err
	}
	var p PaymentCleared
	if err := json.Unmarshal(raw, &p); err != nil || !p.valid() {
		return PaymentCleared{}, domain.ErrMalformedPayload
	}
	return p, nil
}

func (p PaymentCleared) valid() bool {
	for _, field := range []string{p.PaymentReference, p.Currency, p.Channel, p.BankAccount} {
		if strings.TrimSpace(field) == "" {
			return false
		}
	}
	if _, err := time.Parse(time.DateOnly, p.ValueDate); err != nil {
		return false
	}
	if amount, err := domain.ParseDecimal(p.Amount, 9); err != nil || amount.IsZero() {
		return false
	}
	if p.SettledAmount != nil {
		if settled, err := domain.ParseDecimal(*p.SettledAmount, 9); err != nil || settled.IsZero() {
			return false
		}
	}
	return p.Target.valid()
}

func (target *PaymentTarget) valid() bool {
	if target == nil {
		return true
	}
	t := *target
	if t == (PaymentTarget{}) || (t.RegistrationReference == "") != (t.TaxType == "") {
		return false
	}
	for _, field := range []string{t.RegistrationReference, t.TaxType, t.LiabilityReference, t.PlanReference, t.Purpose} {
		if field != "" && strings.TrimSpace(field) == "" {
			return false
		}
	}
	return true
}

// InstructionRefused identifies an unapplied instruction from a non-Filing source.
type InstructionRefused struct {
	SchemaID      string `json:"schema_id"`
	SchemaVersion int    `json:"schema_version"`
	Source        string `json:"source"`
	Message       string `json:"message"`
	Reference     string `json:"reference"`
	Reason        string `json:"reason"`
}

// Schema identifies the refusal for the Accounting outbox.
func (InstructionRefused) Schema() domain.PayloadSchema {
	return domain.VersionOne(SchemaInstructionRefused)
}

// BuildInstructionRefused echoes the business reference, never the full instruction.
func BuildInstructionRefused(source, message, reference, reason string) (InstructionRefused, error) {
	for _, field := range []string{source, message, reference, reason} {
		if strings.TrimSpace(field) == "" {
			return InstructionRefused{}, domain.ErrMalformedPayload
		}
	}
	if source == "urn:civiclevy:filing" {
		return InstructionRefused{}, domain.ErrMalformedPayload
	}
	marker := domain.VersionOne(SchemaInstructionRefused)
	return InstructionRefused{SchemaID: marker.SchemaID, SchemaVersion: marker.SchemaVersion,
		Source: source, Message: message, Reference: reference, Reason: reason}, nil
}

// ReadPaymentInstruction checks authority before interpreting the data. It
// neither applies the instruction nor infers a business outcome from delivery.
func ReadPaymentInstruction(source, action string, raw []byte) (paymentcontract.Instruction, error) {
	def, ok := paymentcontract.Instructions()[action]
	if !ok {
		return nil, ErrKindUnknown
	}
	if source != paymentcontract.Source {
		return nil, ErrSourceNotAuthorised
	}
	in := def.New()
	if err := json.Unmarshal(raw, in); err != nil || in.Marker().SchemaID == "" {
		return nil, domain.ErrMalformedPayload
	}
	if err := in.Marker().CheckSchema(def.Schema); err != nil {
		return nil, err
	}
	if !paymentcontract.Valid(in) {
		return nil, domain.ErrMalformedPayload
	}
	return in, nil
}
