package paymentcontract

import (
	"encoding/json"
	"errors"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// ErrUnknownAction means no schema is registered for a message action.
var ErrUnknownAction = errors.New("unknown-action")

// SchemaSet maps each action to the schemas registered by version.
type SchemaSet map[string]map[int]Definition

// Schemas returns every Payments message schema by action and version.
func Schemas() SchemaSet {
	schemas := SchemaSet{}
	for action, def := range Instructions() {
		schemas[action] = map[int]Definition{1: def}
	}
	schemas[ActionPaymentCleared] = map[int]Definition{
		1: {Schema: SchemaPaymentCleared, New: func() Instruction { return &PaymentCleared{} }},
		2: {Schema: SchemaPaymentCleared, New: func() Instruction { return &PaymentCleared{} }},
	}
	schemas[RefundInterestAction] = map[int]Definition{
		1: {Schema: RefundInterestSchema, New: func() Instruction { return &RefundInterestDue{} }},
		2: {Schema: RefundInterestSchema, New: func() Instruction { return &RefundInterestDueV2{} }},
	}
	schemas[ActionPaymentProblemReported] = map[int]Definition{
		1: {Schema: SchemaPaymentProblemReported, New: func() Instruction { return &PaymentProblemReported{} }},
		2: {Schema: SchemaPaymentProblemReported, New: func() Instruction { return &PaymentProblemReported{} }},
	}
	return schemas
}

// Read parses one message with the schema registered for its action and version.
func (s SchemaSet) Read(action string, raw []byte) (Instruction, error) {
	versions, ok := s[action]
	if !ok {
		return nil, ErrUnknownAction
	}
	var marker domain.PayloadSchema
	if err := json.Unmarshal(raw, &marker); err != nil || marker.SchemaID == "" {
		return nil, domain.ErrMalformedPayload
	}
	if marker.SchemaVersion == 0 {
		return nil, domain.ErrMalformedPayload
	}
	def, ok := versions[marker.SchemaVersion]
	if !ok {
		return nil, domain.ErrUnknownVersion
	}
	allowed := make([]int, 0, len(versions))
	for version, candidate := range versions {
		if candidate.Schema == def.Schema {
			allowed = append(allowed, version)
		}
	}
	if err := marker.CheckSchema(def.Schema, allowed...); err != nil {
		return nil, err
	}
	in := def.New()
	if err := json.Unmarshal(raw, in); err != nil {
		return nil, domain.ErrMalformedPayload
	}
	if !Valid(in) {
		return nil, domain.ErrMalformedPayload
	}
	return in, nil
}

// Read parses one message with the shipped schema set.
func Read(action string, raw []byte) (Instruction, error) {
	return Schemas().Read(action, raw)
}

// ReadPaymentCleared parses cleared-payment evidence with the shipped schema set.
func ReadPaymentCleared(raw []byte) (PaymentCleared, error) {
	return Schemas().ReadPaymentCleared(raw)
}

// ReadPaymentCleared parses cleared-payment evidence with this schema set.
func (s SchemaSet) ReadPaymentCleared(raw []byte) (PaymentCleared, error) {
	in, err := s.Read(ActionPaymentCleared, raw)
	if err != nil {
		return PaymentCleared{}, err
	}
	payment, ok := in.(*PaymentCleared)
	if !ok {
		return PaymentCleared{}, domain.ErrMalformedPayload
	}
	return *payment, nil
}
