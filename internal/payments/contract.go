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
type PaymentCleared = paymentcontract.PaymentCleared

// Outgoing carries a validated payload before enqueue.
type Outgoing struct {
	EventType, Subject string
	Payload            any
}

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
	return Outgoing{EventType: PaymentClearedType, Subject: p.Subject(), Payload: p}, issues, nil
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
	return Outgoing{EventType: paymentcontract.TypePrefix + action, Subject: in.Subject(), Payload: in}, nil, nil
}

func decodeStrict(raw []byte, dst any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return api.ErrBadJSON
	}
	return nil
}
