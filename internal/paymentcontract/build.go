package paymentcontract

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Outgoing carries a validated payload before the sender builds the event.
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
	if def, ok := Instructions()[action]; ok {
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

func buildInstruction(action string, def Definition, fields map[string]json.RawMessage, scale int) (Outgoing, []api.FieldError, error) {
	for name, value := range fields {
		// Only an explicit retry in Payments can allocate another attempt.
		if strings.EqualFold(name, "attempt") {
			return Outgoing{}, nil, api.ErrBadJSON
		}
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
	for _, issue := range Normalise(in, scale) {
		issues = append(issues, api.FieldError{Pointer: issue.Pointer, Reason: issue.Reason, Detail: "Invalid Payments instruction field."})
	}
	if len(issues) > 0 {
		return Outgoing{}, issues, nil
	}
	*in.Marker() = domain.VersionOne(def.Schema)
	return Outgoing{EventType: TypePrefix + action, Subject: in.Subject(), Payload: in}, nil, nil
}

func decodeStrict(raw []byte, dst any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return api.ErrBadJSON
	}
	return nil
}
