package filing_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
)

var eventInstant = time.Date(2026, 12, 24, 9, 30, 0, 0, time.UTC)

type testPayload struct {
	Message string `json:"message"`
}

func (testPayload) Schema() domain.PayloadSchema {
	return domain.VersionOne("TestPayload")
}

type badSchemaPayload struct{}

func (badSchemaPayload) Schema() domain.PayloadSchema {
	return domain.PayloadSchema{SchemaID: "TestPayload", SchemaVersion: 2}
}

type nonObjectPayload string

func (nonObjectPayload) Schema() domain.PayloadSchema {
	return domain.VersionOne("TestPayload")
}

func TestNewEventBuildsFilingEnvelopeAndDecodesForDelivery(t *testing.T) {
	t.Parallel()
	event, err := filing.NewEvent("filing-evt-1", "test_action", "registration-1", 2, 3,
		eventInstant, testPayload{Message: "hello"})
	if err != nil {
		t.Fatalf("NewEvent: %v", err)
	}
	if event.SpecVersion != filing.SpecVersion || event.Source != filing.Source ||
		event.Type != "io.civiclevy.filing.test_action" || event.ID != "filing-evt-1" ||
		event.Subject != "registration-1" || event.Revision != 2 || event.Sequence != 3 ||
		!event.Time.Equal(eventInstant) {
		t.Fatalf("event = %+v", event)
	}
	var data map[string]any
	if err := json.Unmarshal(event.Data, &data); err != nil {
		t.Fatalf("decode event data: %v", err)
	}
	if data["schema_id"] != "TestPayload" || data["schema_version"] != float64(1) ||
		data["message"] != "hello" {
		t.Fatalf("event data = %v", data)
	}
	if err := event.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}

	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := filing.DecodeEvent(raw)
	if err != nil {
		t.Fatalf("DecodeEvent: %v", err)
	}
	if decoded.ID != event.ID || decoded.Source != filing.Source || decoded.Type != event.Type ||
		decoded.Subject != event.Subject || decoded.Sequence != event.Sequence ||
		decoded.Revision != event.Revision || decoded.Action() != "test_action" ||
		decoded.ValidatePayload() != nil {
		t.Fatalf("decoded event = %+v", decoded)
	}
}

type recordingExecer struct {
	calls int
	query string
	err   error
}

func (e *recordingExecer) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	e.calls++
	e.query = sql
	if e.err != nil {
		return pgconn.CommandTag{}, e.err
	}
	return pgconn.NewCommandTag("INSERT 0 1"), nil
}

func TestAppendWritesValidEnvelopeOrReportsDatabaseError(t *testing.T) {
	t.Parallel()
	zone := time.FixedZone("non-UTC", 2*60*60)
	event, err := filing.NewEvent("filing-evt-1", "test_action", "registration-1",
		1, 2, eventInstant.In(zone), testPayload{Message: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	db := &recordingExecer{}
	stored, err := filing.Append(context.Background(), db, event)
	if err != nil {
		t.Fatalf("Append: %v", err)
	}
	if db.calls != 1 || !strings.Contains(db.query, "filing.outbox") {
		t.Fatalf("Append executed %d queries, last %q", db.calls, db.query)
	}
	if stored.ID != event.ID || !stored.Time.Equal(eventInstant) || stored.Time.Location() != time.UTC {
		t.Fatalf("stored event = %+v", stored)
	}
	db.err = errors.New("insert refused")
	if _, err := filing.Append(context.Background(), db, event); err == nil ||
		!strings.Contains(err.Error(), "insert refused") {
		t.Fatalf("Append failing database = %v, want insert error", err)
	}
}

func TestAppendRefusesForeignSourceBeforeDatabase(t *testing.T) {
	t.Parallel()
	event, err := filing.NewEvent("filing-evt-foreign", "test_action", "registration-1",
		1, 1, eventInstant, testPayload{Message: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	event.Source = "urn:civiclevy:registry"
	_, err = filing.Append(context.Background(), nil, event)
	if err == nil || !strings.Contains(err.Error(), "source") ||
		!strings.Contains(err.Error(), "urn:civiclevy:registry") {
		t.Fatalf("Append foreign source = %v, want refusal naming the source", err)
	}
}

func TestAppendRequiresDatabaseWhenEnvelopeIsValid(t *testing.T) {
	t.Parallel()
	event, err := filing.NewEvent("filing-evt-1", "test_action", "registration-1",
		1, 1, eventInstant, testPayload{Message: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := filing.Append(context.Background(), nil, event); err == nil ||
		!strings.Contains(err.Error(), "database unavailable") {
		t.Fatalf("Append without store = %v, want database unavailable", err)
	}
}

func TestNewEventAndValidateRefuseBadEnvelopes(t *testing.T) {
	t.Parallel()
	if _, err := filing.NewEvent("id", "test_action", "subject", 1, 1, eventInstant, nil); err == nil {
		t.Fatal("NewEvent(nil payload) = nil, want error")
	}
	if _, err := filing.NewEvent("id", "test_action", "subject", 1, 1, eventInstant, badSchemaPayload{}); err == nil {
		t.Fatalf("NewEvent(bad schema) = nil, want error")
	}
	if _, err := filing.NewEvent("id", "test_action", "subject", 1, 1, eventInstant, nonObjectPayload("x")); err == nil {
		t.Fatalf("NewEvent(non-object payload) = nil, want error")
	}

	valid, err := filing.NewEvent("id", "test_action", "subject", 1, 1, eventInstant, testPayload{Message: "ok"})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		mutate func(*filing.OutboxEvent)
		want   error
	}{
		{"wrong source", func(e *filing.OutboxEvent) { e.Source = "urn:civiclevy:registry" }, nil},
		{"spec version", func(e *filing.OutboxEvent) { e.SpecVersion = "0.3" }, domain.ErrMalformedPayload},
		{"type prefix", func(e *filing.OutboxEvent) { e.Type = "io.civiclevy.registry.test_action" }, domain.ErrMalformedPayload},
		{"missing id", func(e *filing.OutboxEvent) { e.ID = "" }, domain.ErrMalformedPayload},
		{"missing subject", func(e *filing.OutboxEvent) { e.Subject = "" }, domain.ErrMalformedPayload},
		{"missing time", func(e *filing.OutboxEvent) { e.Time = time.Time{} }, domain.ErrMalformedPayload},
		{"missing sequence", func(e *filing.OutboxEvent) { e.Sequence = 0 }, domain.ErrMalformedPayload},
		{"negative revision", func(e *filing.OutboxEvent) { e.Revision = -1 }, domain.ErrMalformedPayload},
		{"missing data", func(e *filing.OutboxEvent) { e.Data = nil }, domain.ErrMalformedPayload},
		{"missing schema", func(e *filing.OutboxEvent) { e.Data = json.RawMessage(`{"message":"ok"}`) }, domain.ErrMalformedPayload},
		{"unknown version", func(e *filing.OutboxEvent) {
			e.Data = json.RawMessage(`{"schema_id":"TestPayload","schema_version":2}`)
		}, domain.ErrUnknownVersion},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			event := valid
			tc.mutate(&event)
			err := event.Validate()
			if err == nil {
				t.Fatalf("Validate = nil, want error")
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("Validate = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestDecodeEventKeepsPayloadErrorsForTheDeliveryAttempt(t *testing.T) {
	t.Parallel()
	valid, err := filing.NewEvent("filing-evt-1", "test_action", "registration-1",
		1, 1, eventInstant, testPayload{Message: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := filing.DecodeEvent([]byte(`{`)); err == nil {
		t.Fatal("DecodeEvent malformed transport = nil, want error")
	}

	unknown := valid
	unknown.Data = json.RawMessage(`{"schema_id":"TestPayload","schema_version":9}`)
	rawUnknown, err := json.Marshal(unknown)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := filing.DecodeEvent(rawUnknown)
	if err != nil {
		t.Fatalf("DecodeEvent unknown version: %v", err)
	}
	if !errors.Is(decoded.ValidatePayload(), domain.ErrUnknownVersion) {
		t.Fatalf("ValidatePayload = %v, want %v", decoded.ValidatePayload(), domain.ErrUnknownVersion)
	}

	malformed := valid
	malformed.Data = json.RawMessage(`[]`)
	rawMalformed, err := json.Marshal(malformed)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err = filing.DecodeEvent(rawMalformed)
	if err != nil {
		t.Fatalf("DecodeEvent malformed payload: %v", err)
	}
	if !errors.Is(decoded.ValidatePayload(), domain.ErrMalformedPayload) {
		t.Fatalf("ValidatePayload = %v, want %v", decoded.ValidatePayload(), domain.ErrMalformedPayload)
	}
}
