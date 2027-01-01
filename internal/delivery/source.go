package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// TableNames names the outbox and delivery tables owned by one source. Names
// may be schema qualified, such as "filing.outbox".
type TableNames struct {
	Outbox      string
	Deliveries  string
	Attempts    string
	DeadLetters string
}

// Decoder turns one stored cloud event envelope into a dispatchable Event. A
// malformed payload belongs on Event.PayloadError so it fails its delivery
// attempt; only an undecodable transport envelope is returned as an error.
type Decoder func(envelope []byte) (Event, error)

// Source describes one transactional outbox the dispatcher reads: its tables,
// the CloudEvents source value every stored envelope carries and the decoder
// for its envelope format. Name identifies the source in subscriptions.
type Source struct {
	Name              string
	CloudEventsSource string
	Tables            TableNames
	Decode            Decoder
	OfficeScope       OfficeScope
	// Store is the database store that owns this source's tables. A nil Store
	// uses the dispatcher's default store, which keeps the registry source on
	// the registry runtime role while Filing reads through its own role.
	Store *store.Store
}

// Event is the transport-neutral form of one decoded outbox envelope. Routing
// metadata is decoded by the source so subscriptions need not know the payload
// schema. Data holds the JSON payload before grant projection.
type Event struct {
	SpecVersion string
	ID          string
	Source      string
	Type        string
	Subject     string
	Time        time.Time
	Sequence    int
	Data        json.RawMessage

	Revision    int
	Action      string
	TargetKind  string
	Destination string

	// PayloadError records an invalid payload on the attempt instead of
	// aborting the dispatch pass.
	PayloadError error

	legacy *outbox.Event
}

const registrySourceName = "registry"

// RegistrySource returns the registry outbox source with the built-in table
// names, CloudEvents source value and envelope decoder.
func RegistrySource() Source {
	return Source{
		Name:              registrySourceName,
		OfficeScope:       registryOfficeScope,
		CloudEventsSource: outbox.Source,
		Tables: TableNames{
			Outbox:      "registry.domain_events_outbox",
			Deliveries:  "registry.event_delivery",
			Attempts:    "registry.event_delivery_attempt",
			DeadLetters: "registry.event_dead_letter",
		},
		Decode: decodeRegistryEnvelope,
	}
}

func decodeRegistryEnvelope(raw []byte) (Event, error) {
	var native outbox.Event
	var envelope struct {
		*outbox.Event
		Data json.RawMessage `json:"data"`
	}
	envelope.Event = &native
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return Event{}, err
	}
	var payloadError error
	if err := json.Unmarshal(envelope.Data, &native.Data); err != nil || string(envelope.Data) == "null" {
		payloadError = domain.ErrMalformedPayload
	} else {
		payloadError = native.ValidatePayload()
	}
	return Event{
		SpecVersion:  native.SpecVersion,
		ID:           native.ID,
		Source:       native.Source,
		Type:         native.Type,
		Subject:      native.Subject,
		Time:         native.Time,
		Sequence:     native.Sequence,
		Data:         envelope.Data,
		Revision:     native.Data.Revision,
		Action:       native.Data.Action,
		TargetKind:   native.Data.TargetKind,
		Destination:  native.Data.Destination,
		PayloadError: payloadError,
		legacy:       &native,
	}, nil
}

var sourceName = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)

var tableIdentifier = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)

func validTableName(name string) bool {
	parts := strings.Split(name, ".")
	if len(parts) == 0 || len(parts) > 2 {
		return false
	}
	for _, part := range parts {
		if !tableIdentifier.MatchString(part) {
			return false
		}
	}
	return true
}

type sourceBinding struct {
	progress *atomic.Pointer[materialized]
	spec     Source
	tables   TableNames
	store    *store.Store
}

func bindSource(s Source) (sourceBinding, error) {
	if strings.TrimSpace(s.Name) == "" {
		return sourceBinding{}, fmt.Errorf("source name is required")
	}
	if !sourceName.MatchString(s.Name) {
		return sourceBinding{}, fmt.Errorf("source name %q is invalid for delivery handles", s.Name)
	}
	if strings.TrimSpace(s.CloudEventsSource) == "" {
		return sourceBinding{}, fmt.Errorf("source %q cloud events source is required", s.Name)
	}
	if s.Decode == nil {
		return sourceBinding{}, fmt.Errorf("source %q envelope decoder is required", s.Name)
	}
	for label, name := range map[string]string{
		"outbox":       s.Tables.Outbox,
		"deliveries":   s.Tables.Deliveries,
		"attempts":     s.Tables.Attempts,
		"dead letters": s.Tables.DeadLetters,
	} {
		if !validTableName(name) {
			return sourceBinding{}, fmt.Errorf("source %q %s table %q is invalid", s.Name, label, name)
		}
	}
	return sourceBinding{spec: s, tables: s.Tables, store: s.Store, progress: new(atomic.Pointer[materialized])}, nil
}

func decodeSourceEnvelope(binding *sourceBinding, raw []byte) (Event, error) {
	event, err := binding.spec.Decode(raw)
	if err != nil {
		return Event{}, err
	}
	if event.PayloadError == nil && event.Source != binding.spec.CloudEventsSource {
		return Event{}, fmt.Errorf("event source %q does not match source %q", event.Source, binding.spec.CloudEventsSource)
	}
	return event, nil
}

func (b *sourceBinding) name() string {
	if b == nil {
		return ""
	}
	return b.spec.Name
}

// EventSender delivers a transport-neutral Event from any outbox source.
type EventSender interface {
	SendEvent(ctx context.Context, destination string, event Event) error
}

// EventSenderFunc adapts a function to EventSender.
type EventSenderFunc func(ctx context.Context, destination string, event Event) error

// SendEvent calls f.
func (f EventSenderFunc) SendEvent(ctx context.Context, destination string, event Event) error {
	return f(ctx, destination, event)
}
