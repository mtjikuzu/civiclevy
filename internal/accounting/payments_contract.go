package accounting

import (
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

// Versioned schema names for settlement evidence and refusals.
const (
	SchemaPaymentCleared     = paymentcontract.SchemaPaymentCleared
	SchemaInstructionRefused = "InstructionRefused"
)

// PaymentCleared is Accounting's view of settlement evidence. A payment can
// arrive without a known account or allocation instructions.
type PaymentCleared paymentcontract.PaymentCleared

// PaymentTarget carries the sender's allocation instructions when known.
type PaymentTarget = paymentcontract.Target

// ReadPaymentCleared checks the wire contract only. Currency, pack precision
// and the existence of any target are decisions for receipt intake.
func ReadPaymentCleared(raw []byte) (PaymentCleared, error) {
	payment, err := paymentcontract.ReadPaymentCleared(raw)
	if err != nil {
		return PaymentCleared{}, err
	}
	return PaymentCleared(payment), nil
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
	schemas := paymentcontract.Schemas()
	if _, ok := schemas[action]; !ok {
		return nil, ErrKindUnknown
	}
	if source != paymentcontract.Source {
		return nil, ErrSourceNotAuthorised
	}
	return schemas.Read(action, raw)
}
