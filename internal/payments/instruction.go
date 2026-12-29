package payments

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

// Instruction states.
const (
	InstructionStateSent     = "sent"
	InstructionStateAnswered = "answered"
	InstructionStateRefused  = "refused"
)

// History actions and target kind for Payments instructions.
const (
	instructionTargetKind     = "payment_instruction"
	instructionSentAction     = "instruction_sent"
	instructionParkedAction   = "instruction_parked"
	instructionAnsweredAction = "instruction_answered"
	instructionRefusedAction  = "instruction_refused"
	instructionAlertAction    = "instruction_alert_raised"
	instructionStateField     = "state"
)

// Instruction is one logged Payments instruction and the ledger's answer.
type Instruction struct {
	ID            int64      `json:"id"`
	Source        string     `json:"source"`
	Message       string     `json:"message"`
	Reference     string     `json:"reference"`
	ContentSHA256 string     `json:"content_sha256"`
	State         string     `json:"state"`
	SentAt        time.Time  `json:"sent_at"`
	AnsweredAt    *time.Time `json:"answered_at,omitempty"`
	RefusedAt     *time.Time `json:"refused_at,omitempty"`
	Reason        string     `json:"reason,omitempty"`
	AlertedAt     *time.Time `json:"alerted_at,omitempty"`
	Revision      int        `json:"revision"`
}

// InstructionKey names one instruction within the Payments source.
type InstructionKey struct {
	Message   string
	Reference string
}

// ParkedInstruction is a follow-up instruction held until its parent is answered.
type ParkedInstruction struct {
	Message   string
	Reference string
	Payload   paymentcontract.Instruction
}

// InstructionRequest is one Payments instruction to append in the caller's transaction.
type InstructionRequest struct {
	Message   string
	Reference string
	Payload   paymentcontract.Instruction
	Parked    *ParkedInstruction
}

type instructionRecord struct {
	Instruction
	AlertRunID int64           `json:"alert_run_id,omitempty"`
	Parked     json.RawMessage `json:"parked,omitempty"`
}

type preparedMessage struct {
	message       string
	reference     string
	subject       string
	contentSHA256 string
	eventID       string
	data          json.RawMessage
}

type parkedMessage struct {
	Message       string          `json:"message"`
	Reference     string          `json:"reference"`
	Subject       string          `json:"subject"`
	ContentSHA256 string          `json:"content_sha256"`
	Data          json.RawMessage `json:"data"`
}

var instructionTransitions = map[string]map[string]bool{
	InstructionStateSent: {
		InstructionStateAnswered: true,
		InstructionStateRefused:  true,
	},
}

func transitionInstruction(from, to string) error {
	if instructionTransitions[from][to] {
		return nil
	}
	return domain.NewConflict(domain.ReasonInvalidState, "/state", "Invalid Payments instruction transition.")
}

func instructionTarget(message, reference string) string {
	return message + ":" + reference
}

func instructionEventID(message, reference string) string {
	return "instruction:" + message + ":" + reference
}

func (r instructionRecord) view() Instruction {
	return r.Instruction
}

func prepareInstructionMessage(message, reference string, payload paymentcontract.Instruction) (preparedMessage, error) {
	if strings.TrimSpace(message) == "" || strings.TrimSpace(reference) == "" || payload == nil {
		return preparedMessage{}, fmt.Errorf("%w: instruction message, reference and payload are required", domain.ErrMalformedPayload)
	}
	schemas := paymentcontract.Schemas()
	versions, ok := schemas[message]
	if !ok {
		return preparedMessage{}, fmt.Errorf("%w: unknown Payments instruction %q", domain.ErrMalformedPayload, message)
	}
	marker := payload.Marker()
	if marker == nil || marker.SchemaID == "" || marker.SchemaVersion == 0 {
		return preparedMessage{}, fmt.Errorf("%w: missing Payments instruction schema marker", domain.ErrMalformedPayload)
	}
	var schemaID string
	allowed := make([]int, 0, len(versions))
	for version, definition := range versions {
		allowed = append(allowed, version)
		if schemaID == "" {
			schemaID = definition.Schema
		}
	}
	if err := marker.CheckSchema(schemaID, allowed...); err != nil {
		return preparedMessage{}, err
	}
	if !paymentcontract.Valid(payload) {
		return preparedMessage{}, fmt.Errorf("%w: invalid Payments instruction payload", domain.ErrMalformedPayload)
	}
	subject := payload.Subject()
	if strings.TrimSpace(subject) == "" {
		return preparedMessage{}, fmt.Errorf("%w: instruction subject is required", domain.ErrMalformedPayload)
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return preparedMessage{}, fmt.Errorf("%w: encode Payments instruction: %w", domain.ErrMalformedPayload, err)
	}
	sum := sha256.Sum256(data)
	return preparedMessage{
		message: message, reference: reference, subject: subject,
		contentSHA256: hex.EncodeToString(sum[:]),
		eventID:       instructionEventID(message, reference),
		data:          data,
	}, nil
}

func prepareParkedMessage(in ParkedInstruction) (parkedMessage, error) {
	prepared, err := prepareInstructionMessage(in.Message, in.Reference, in.Payload)
	if err != nil {
		return parkedMessage{}, err
	}
	return parkedMessage{
		Message: prepared.message, Reference: prepared.reference,
		Subject: prepared.subject, ContentSHA256: prepared.contentSHA256,
		Data: prepared.data,
	}, nil
}
