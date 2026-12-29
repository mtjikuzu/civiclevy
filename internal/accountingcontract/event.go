// Package accountingcontract defines the outbox shared by Accounting and its test double.
package accountingcontract

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	// SourceName identifies the accounting outbox in dispatcher subscriptions.
	SourceName = "accounting"
	// Source is the CloudEvents source attribute of accounting events.
	Source = "urn:civiclevy:accounting"
	// SpecVersion is the CloudEvents version accounting writes to its outbox.
	SpecVersion = "1.0"
	// ActionInstructionRefused names an unapplied non-Filing instruction.
	ActionInstructionRefused = "instruction_refused"
	// SchemaInstructionRefused identifies the refusal payload.
	SchemaInstructionRefused = "InstructionRefused"
	// ActionInstructionApplied names an instruction that changed the ledger.
	ActionInstructionApplied = "instruction_applied"
	// SchemaInstructionApplied identifies the applied instruction payload.
	SchemaInstructionApplied = "InstructionApplied"
	// ActionPaymentProblemClosed names a closed problem payment answer.
	ActionPaymentProblemClosed = "payment_problem_closed"
	// SchemaPaymentProblemClosed identifies the closed problem payload.
	SchemaPaymentProblemClosed = "PaymentProblemClosed"
	// ActionRefundInterestCredited names interest credited to a refund payable.
	ActionRefundInterestCredited = "refund_interest_credited"
	// SchemaRefundInterestCredited identifies the credited interest payload.
	SchemaRefundInterestCredited = "RefundInterestCredited"
	// ActionRefundOffsetApplied names an agency offset applied to a refund payable.
	ActionRefundOffsetApplied = "refund_offset_applied"
	// SchemaRefundOffsetApplied identifies the applied offset payload.
	SchemaRefundOffsetApplied = "RefundOffsetApplied"
	// ActionLiabilityHandoffAcknowledged is accounting's acknowledgement action.
	ActionLiabilityHandoffAcknowledged = "liability_handoff_acknowledged"
	// ActionLiabilityHandoffRefused is accounting's refusal action.
	ActionLiabilityHandoffRefused = "liability_handoff_refused"
	// SchemaLiabilityHandoffAcknowledged names the acknowledgement payload.
	SchemaLiabilityHandoffAcknowledged = "LiabilityHandoffAcknowledged"
	// SchemaLiabilityHandoffRefused names the refusal payload.
	SchemaLiabilityHandoffRefused = "LiabilityHandoffRefused"
	// SchemaLiabilityHandoffRequested names the consumed handoff payload.
	SchemaLiabilityHandoffRequested = "LiabilityHandoffRequested"
	// SchemaVersion is the only supported contract version.
	SchemaVersion = 1

	eventTypePrefix = "io.civiclevy.accounting."
)

// Payload is a typed accounting event payload.
type Payload interface {
	Schema() domain.PayloadSchema
}

// OutboxEvent is one CloudEvents 1.0 envelope stored in accounting.outbox.
type OutboxEvent struct {
	SpecVersion string          `json:"specversion"`
	ID          string          `json:"id"`
	Source      string          `json:"source"`
	Type        string          `json:"type"`
	Subject     string          `json:"subject"`
	Time        time.Time       `json:"time"`
	Sequence    int             `json:"sequence"`
	Revision    int             `json:"revision,omitempty"`
	Data        json.RawMessage `json:"data"`
}

// EventType builds the CloudEvents type for one accounting action.
func EventType(action string) string {
	return eventTypePrefix + action
}

func actionFromType(eventType string) (string, bool) {
	action, found := strings.CutPrefix(eventType, eventTypePrefix)
	if !found || action == "" {
		return "", false
	}
	return action, true
}

// Action returns the action suffix of the CloudEvents type, or the empty string.
func (e OutboxEvent) Action() string {
	action, _ := actionFromType(e.Type)
	return action
}

// NewEvent builds and validates one accounting envelope from a typed payload.
func NewEvent(id, action, subject string, revision, sequence int, at time.Time, payload Payload) (OutboxEvent, error) {
	event := OutboxEvent{
		SpecVersion: SpecVersion,
		ID:          id,
		Source:      Source,
		Type:        EventType(action),
		Subject:     subject,
		Time:        at.UTC(),
		Sequence:    sequence,
		Revision:    revision,
	}
	data, err := encodePayload(action, payload)
	if err != nil {
		return OutboxEvent{}, err
	}
	event.Data = data
	if err := event.Validate(); err != nil {
		return OutboxEvent{}, err
	}
	return event, nil
}

func encodePayload(action string, payload Payload) (json.RawMessage, error) {
	if payload == nil {
		return nil, errors.New("accounting event payload is required")
	}
	if payload.Schema() != domain.VersionOne(expectedSchema(action)) {
		return nil, fmt.Errorf("invalid accounting payload for action %q", action)
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("encode accounting payload: %w", err)
	}
	return data, nil
}

// Validate checks the envelope and payload marker.
func (e OutboxEvent) Validate() error {
	if e.Source != Source {
		return fmt.Errorf("accounting event source %q is not %q", e.Source, Source)
	}
	return e.ValidatePayload()
}

// ValidatePayload checks the accounting envelope fields and payload schema
// without checking the CloudEvents source, which the dispatcher verifies.
func (e OutboxEvent) ValidatePayload() error {
	if e.SpecVersion != SpecVersion {
		return fmt.Errorf("%w: accounting event specversion %q", domain.ErrMalformedPayload, e.SpecVersion)
	}
	action, ok := actionFromType(e.Type)
	if !ok || expectedSchema(action) == "" {
		return fmt.Errorf("%w: accounting event type %q", domain.ErrMalformedPayload, e.Type)
	}
	if e.ID == "" || e.Subject == "" || e.Time.IsZero() || e.Sequence < 1 || e.Revision < 0 {
		return fmt.Errorf("%w: incomplete accounting event envelope", domain.ErrMalformedPayload)
	}
	return validatePayloadSchema(e.Data, expectedSchema(action))
}

var schemasByAction = map[string]string{
	ActionLiabilityHandoffAcknowledged: SchemaLiabilityHandoffAcknowledged,
	ActionInstructionRefused:           SchemaInstructionRefused,
	ActionInstructionApplied:           SchemaInstructionApplied,
	ActionPaymentProblemClosed:         SchemaPaymentProblemClosed,
	ActionLiabilityHandoffRefused:      SchemaLiabilityHandoffRefused,
	"liability_settlement_changed":     "LiabilitySettlementChanged",
	"period_closed":                    "PeriodClosed",
	"fiscal_year_closed":               "FiscalYearClosed",
	"charge_posted":                    "ChargePosted",
	"statement_issued":                 "StatementIssued",
	"bank_statement_loaded":            "BankStatementLoaded",
	"payment_held_in_suspense":         "PaymentHeldInSuspense",
	"payment_allocated":                "PaymentAllocated",
	"payment_reversed":                 "PaymentReversed",
	"suspense_cleared":                 "SuspenseCleared",
	"account_balance_changed":          "AccountBalanceChanged",
	"arrears_escalated":                "ArrearsEscalated",
	"refund_reserved":                  "RefundReserved",
	"refund_ready":                     "RefundReady",
	"refund_settled":                   "RefundSettled",
	"refund_returned":                  "RefundReturned",
	ActionRefundInterestCredited:       SchemaRefundInterestCredited,
	ActionRefundOffsetApplied:          SchemaRefundOffsetApplied,
	"plan_booked":                      "PlanBooked",
	"plan_settled":                     "PlanSettled",
	"plan_unwound":                     "PlanUnwound",
}

func expectedSchema(action string) string {
	return schemasByAction[action]
}

func validatePayloadSchema(raw json.RawMessage, wantSchema string) error {
	if len(raw) == 0 {
		return fmt.Errorf("%w: missing accounting event data", domain.ErrMalformedPayload)
	}
	var payload struct {
		SchemaID      string `json:"schema_id"`
		SchemaVersion int    `json:"schema_version"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return fmt.Errorf("%w: decode accounting event data: %w", domain.ErrMalformedPayload, err)
	}
	if payload.SchemaID == "" || payload.SchemaVersion == 0 {
		return fmt.Errorf("%w: missing accounting payload schema marker", domain.ErrMalformedPayload)
	}
	if payload.SchemaVersion != SchemaVersion {
		return fmt.Errorf("%w: accounting payload schema %s version %d",
			domain.ErrUnknownVersion, payload.SchemaID, payload.SchemaVersion)
	}
	if payload.SchemaID != wantSchema {
		return fmt.Errorf("%w: accounting payload schema %q, want %q",
			domain.ErrMalformedPayload, payload.SchemaID, wantSchema)
	}
	return nil
}

// DecodeEvent parses one stored accounting envelope. A malformed transport
// envelope returns an error; invalid fields or payload are left for
// ValidatePayload so a delivery attempt can record them.
func DecodeEvent(raw []byte) (OutboxEvent, error) {
	var event OutboxEvent
	if err := json.Unmarshal(raw, &event); err != nil {
		return OutboxEvent{}, fmt.Errorf("decode accounting event envelope: %w", err)
	}
	return event, nil
}
