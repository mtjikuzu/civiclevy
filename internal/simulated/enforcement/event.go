package enforcement

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	// SourceName identifies the enforcement outbox in dispatcher subscriptions.
	SourceName = "enforcement"
	// Source is the CloudEvents source attribute of enforcement events.
	Source = "urn:civiclevy:enforcement"
	// SpecVersion is the CloudEvents version enforcement writes to its outbox.
	SpecVersion = "1.0"
	// FilingSource is the CloudEvents source of non-filer case requests.
	FilingSource = "urn:civiclevy:filing"
	// FilingCaseRequestedType is the CloudEvents type of a case request.
	FilingCaseRequestedType = "io.civiclevy.filing.non_filer_case_requested"
	// Destination is the dispatcher destination for case requests.
	Destination = "enforcement"

	// ActionReliefHoldPlaced is enforcement's hold placement action.
	ActionReliefHoldPlaced = "relief_hold_placed"
	// ActionReliefHoldLifted is enforcement's hold lifting action.
	ActionReliefHoldLifted = "relief_hold_lifted"
	// SchemaReliefHoldPlaced names the placed hold payload.
	SchemaReliefHoldPlaced = "ReliefHoldPlaced"
	// SchemaReliefHoldLifted names the lifted hold payload.
	SchemaReliefHoldLifted = "ReliefHoldLifted"
	// SchemaNonFilerCaseRequested names the consumed case request payload.
	SchemaNonFilerCaseRequested = "NonFilerCaseRequested"
	// SchemaVersion is the only supported contract version.
	SchemaVersion = 1

	eventTypePrefix = "io.civiclevy.enforcement."
)

// Payload is a typed enforcement event payload.
type Payload interface {
	Schema() domain.PayloadSchema
}

// OutboxEvent is one CloudEvents 1.0 envelope stored in enforcement.outbox.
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

// EventType builds the CloudEvents type for one enforcement action.
func EventType(action string) string {
	return eventTypePrefix + action
}

// Action returns the action suffix of the CloudEvents type, or the empty string.
func (e OutboxEvent) Action() string {
	action, ok := strings.CutPrefix(e.Type, eventTypePrefix)
	if !ok {
		return ""
	}
	return action
}

// NewEvent builds and validates one enforcement envelope from a typed payload.
func NewEvent(id, action, subject string, revision, sequence int, at time.Time,
	payload Payload,
) (OutboxEvent, error) {
	if payload == nil {
		return OutboxEvent{}, errors.New("enforcement event payload is required")
	}
	want := schemaForAction(action)
	if want == "" || payload.Schema() != domain.VersionOne(want) {
		return OutboxEvent{}, fmt.Errorf("invalid enforcement payload for action %q", action)
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return OutboxEvent{}, fmt.Errorf("encode enforcement payload: %w", err)
	}
	event := OutboxEvent{
		SpecVersion: SpecVersion,
		ID:          id,
		Source:      Source,
		Type:        EventType(action),
		Subject:     subject,
		Time:        at.UTC(),
		Sequence:    sequence,
		Revision:    revision,
		Data:        data,
	}
	if err := event.Validate(); err != nil {
		return OutboxEvent{}, err
	}
	return event, nil
}

// Validate checks the envelope and payload marker.
func (e OutboxEvent) Validate() error {
	if e.Source != Source {
		return fmt.Errorf("enforcement event source %q is not %q", e.Source, Source)
	}
	return e.ValidatePayload()
}

// ValidatePayload checks the envelope fields and payload schema without
// checking the CloudEvents source, which the dispatcher verifies.
func (e OutboxEvent) ValidatePayload() error {
	if e.SpecVersion != SpecVersion {
		return fmt.Errorf("%w: enforcement event specversion %q",
			domain.ErrMalformedPayload, e.SpecVersion)
	}
	action, ok := strings.CutPrefix(e.Type, eventTypePrefix)
	if !ok || action == "" || schemaForAction(action) == "" {
		return fmt.Errorf("%w: enforcement event type %q", domain.ErrMalformedPayload, e.Type)
	}
	if e.ID == "" || e.Subject == "" || e.Time.IsZero() || e.Sequence < 1 || e.Revision < 0 {
		return fmt.Errorf("%w: incomplete enforcement event envelope", domain.ErrMalformedPayload)
	}
	return validateEventData(e.Data, schemaForAction(action))
}

func schemaForAction(action string) string {
	switch action {
	case ActionReliefHoldPlaced:
		return SchemaReliefHoldPlaced
	case ActionReliefHoldLifted:
		return SchemaReliefHoldLifted
	default:
		return ""
	}
}

func validateEventData(raw json.RawMessage, wantSchema string) error {
	if len(raw) == 0 {
		return fmt.Errorf("%w: missing enforcement event data", domain.ErrMalformedPayload)
	}
	var marker struct {
		SchemaID      string `json:"schema_id"`
		SchemaVersion int    `json:"schema_version"`
	}
	if err := json.Unmarshal(raw, &marker); err != nil {
		return fmt.Errorf("%w: decode enforcement event data: %w", domain.ErrMalformedPayload, err)
	}
	if marker.SchemaID == "" || marker.SchemaVersion == 0 {
		return fmt.Errorf("%w: missing enforcement payload schema marker", domain.ErrMalformedPayload)
	}
	if marker.SchemaVersion != SchemaVersion {
		return fmt.Errorf("%w: enforcement payload schema %s version %d",
			domain.ErrUnknownVersion, marker.SchemaID, marker.SchemaVersion)
	}
	if marker.SchemaID != wantSchema {
		return fmt.Errorf("%w: enforcement payload schema %q, want %q",
			domain.ErrMalformedPayload, marker.SchemaID, wantSchema)
	}
	return nil
}

// DecodeEvent parses one stored enforcement envelope. A malformed transport
// envelope returns an error; invalid fields or payload are left for
// ValidatePayload so a delivery attempt can record them.
func DecodeEvent(raw []byte) (OutboxEvent, error) {
	var event OutboxEvent
	if err := json.Unmarshal(raw, &event); err != nil {
		return OutboxEvent{}, fmt.Errorf("decode enforcement event envelope: %w", err)
	}
	return event, nil
}
