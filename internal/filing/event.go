package filing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	// SourceName identifies the Filing outbox in dispatcher subscriptions.
	SourceName = "filing"
	// Source is the CloudEvents source attribute every Filing event carries.
	Source = "urn:civiclevy:filing"
	// SpecVersion is the CloudEvents version Filing writes to its outbox.
	SpecVersion = "1.0"

	eventTypePrefix = "io.civiclevy.filing."
)

// Payload is a typed Filing event payload. Its JSON object carries the schema
// identity returned by Schema under schema_id and schema_version.
type Payload interface {
	Schema() domain.PayloadSchema
}

// Execer is the database handle Append writes through. Transactions, pools
// and store.DBTX values all satisfy it.
type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// OutboxEvent is one CloudEvents 1.0 envelope stored in filing.outbox. Revision is
// the subject revision used to order delivery alongside Sequence.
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

// EventType builds the CloudEvents type for one Filing action.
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

// NewEvent builds one Filing envelope from a typed payload. The payload's
// schema id and version are written into the JSON data object.
func NewEvent(id, action, subject string, revision, sequence int, at time.Time, payload Payload) (OutboxEvent, error) {
	if payload == nil {
		return OutboxEvent{}, errors.New("filing event payload is required")
	}
	data, err := encodePayload(payload)
	if err != nil {
		return OutboxEvent{}, err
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

func encodePayload(payload Payload) (json.RawMessage, error) {
	schema := payload.Schema()
	if schema.SchemaID == "" || schema.SchemaVersion != 1 {
		return nil, fmt.Errorf("invalid Filing payload schema %q version %d",
			schema.SchemaID, schema.SchemaVersion)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("encode Filing event payload: %w", err)
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		return nil, fmt.Errorf("%w: Filing event payload must be an object", domain.ErrMalformedPayload)
	}
	id, err := json.Marshal(schema.SchemaID)
	if err != nil {
		return nil, fmt.Errorf("encode Filing payload schema id: %w", err)
	}
	version, err := json.Marshal(schema.SchemaVersion)
	if err != nil {
		return nil, fmt.Errorf("encode Filing payload schema version: %w", err)
	}
	object["schema_id"] = id
	object["schema_version"] = version
	encoded, err := json.Marshal(object)
	if err != nil {
		return nil, fmt.Errorf("encode Filing event payload: %w", err)
	}
	return encoded, nil
}

// Validate checks the envelope and the payload schema marker. It refuses a
// source other than urn:civiclevy:filing.
func (e OutboxEvent) Validate() error {
	if e.Source != Source {
		return fmt.Errorf("filing event source %q is not %q", e.Source, Source)
	}
	return e.validatePayload()
}

// Action returns the action suffix of the CloudEvents type, or the empty
// string when the type is not a Filing event type.
func (e OutboxEvent) Action() string {
	action, _ := actionFromType(e.Type)
	return action
}

// ValidatePayload checks the Filing envelope fields and the payload schema
// marker without checking the CloudEvents source, which the dispatcher's
// source registration verifies separately.
func (e OutboxEvent) ValidatePayload() error {
	return e.validatePayload()
}

func (e OutboxEvent) validatePayload() error {
	if e.SpecVersion != SpecVersion {
		return fmt.Errorf("%w: Filing event specversion %q", domain.ErrMalformedPayload, e.SpecVersion)
	}
	if _, ok := actionFromType(e.Type); !ok {
		return fmt.Errorf("%w: Filing event type %q", domain.ErrMalformedPayload, e.Type)
	}
	if e.ID == "" || e.Subject == "" || e.Time.IsZero() || e.Sequence < 1 || e.Revision < 0 {
		return fmt.Errorf("%w: incomplete Filing event envelope", domain.ErrMalformedPayload)
	}
	return validatePayloadSchema(e.Data)
}

func validatePayloadSchema(raw json.RawMessage) error {
	if len(raw) == 0 {
		return fmt.Errorf("%w: missing Filing event data", domain.ErrMalformedPayload)
	}
	var payload struct {
		SchemaID      string `json:"schema_id"`
		SchemaVersion int    `json:"schema_version"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return fmt.Errorf("%w: decode Filing event data: %w", domain.ErrMalformedPayload, err)
	}
	if payload.SchemaID == "" || payload.SchemaVersion == 0 {
		return fmt.Errorf("%w: missing Filing payload schema marker", domain.ErrMalformedPayload)
	}
	if payload.SchemaVersion != 1 {
		return fmt.Errorf("%w: Filing payload schema %s version %d",
			domain.ErrUnknownVersion, payload.SchemaID, payload.SchemaVersion)
	}
	return nil
}

// Append stores one Filing event in filing.outbox through db, which may be a
// pool or a transaction. Writes made inside a transaction roll back with it.
func Append(ctx context.Context, db Execer, event OutboxEvent) (OutboxEvent, error) {
	if err := event.Validate(); err != nil {
		return OutboxEvent{}, err
	}
	if db == nil {
		return OutboxEvent{}, errors.New("filing outbox database unavailable")
	}
	event.Time = event.Time.UTC()
	envelope, err := json.Marshal(event)
	if err != nil {
		return OutboxEvent{}, fmt.Errorf("encode Filing event envelope: %w", err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO filing.outbox
		(event_id, specversion, event_type, source, subject, revision, sequence,
		 event_time, data, envelope)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		event.ID, event.SpecVersion, event.Type, event.Source, event.Subject,
		event.Revision, event.Sequence, event.Time, []byte(event.Data), envelope,
	); err != nil {
		return OutboxEvent{}, fmt.Errorf("append Filing event: %w", err)
	}
	return event, nil
}

// DecodeEvent parses one stored Filing envelope. A malformed transport
// envelope returns an error; invalid envelope fields or payload are left for
// ValidatePayload so a delivery attempt can record them.
func DecodeEvent(raw []byte) (OutboxEvent, error) {
	var event OutboxEvent
	if err := json.Unmarshal(raw, &event); err != nil {
		return OutboxEvent{}, fmt.Errorf("decode Filing event envelope: %w", err)
	}
	return event, nil
}
