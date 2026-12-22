package outbox

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestE16dEventSchemaCompatibility(t *testing.T) {
	t.Parallel()
	original := NewEvent(Transition{Subject: "example", Revision: 1, Action: "submitted", Time: outboxTime}, 1)
	requireEqual(t, "builder schema", original.Data.SchemaID, "TransitionData")
	bad := original
	bad.Subject = ""
	requireTrue(t, "missing subject", errors.Is(bad.ValidatePayload(), domain.ErrMalformedPayload))
	for _, tc := range []struct {
		name, patch string
		want        error
	}{
		{"optional extension", `{"future_detail":"ignored"}`, nil},
		{"empty action", `{"action":""}`, domain.ErrMalformedPayload},
		{"other component", `{"schema_id":"Request"}`, domain.ErrMalformedPayload},
		{"missing version", `{"schema_version":0}`, domain.ErrMalformedPayload},
		{"missing identifier", `{"schema_id":""}`, domain.ErrMalformedPayload},
		{"future version", `{"schema_version":99}`, domain.ErrUnknownVersion},
		{"wrong operation", `{"action":"withdrawn"}`, domain.ErrMalformedPayload},
		{"missing target", `{"target":""}`, domain.ErrMalformedPayload},
		{"missing revision", `{"revision":0}`, domain.ErrMalformedPayload},
		{"missing fields", `{"changed_fields":null}`, domain.ErrMalformedPayload},
	} {
		e := original
		requireNoError(t, tc.name, json.Unmarshal([]byte(tc.patch), &e.Data))
		if err := e.ValidatePayload(); !errors.Is(err, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, err, tc.want)
		}
	}
}

func TestE16dTaskSchemaCompatibility(t *testing.T) {
	t.Parallel()
	const fields = `"task_id":7,"destination":"accounting","ordering_key":"case:301","idempotency_key":"demo","task_payload":{"case_reference":"301","action":"refund","deadline":"2026-12-17T12:00:00Z"}`
	for _, tc := range []struct {
		name, markers string
		want          error
	}{
		{"legacy task", `"schema_version":1`, nil},
		{"current task", `"schema_id":"TransitionData","schema_version":1`, nil},
		{"wrong schema", `"schema_id":"Request","schema_version":1`, domain.ErrMalformedPayload},
		{"future task", `"schema_id":"TransitionData","schema_version":99`, domain.ErrUnknownVersion},
	} {
		task, err := DecodeTaskEventPayload([]byte("{" + tc.markers + "," + fields + "}"))
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, err, tc.want)
		}
		if err == nil {
			requireEqual(t, "task key", task.IdempotencyKey, "demo")
		}
	}
}
