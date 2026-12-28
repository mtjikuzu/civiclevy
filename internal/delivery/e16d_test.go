package delivery

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestE16dLegacyAndVersionOneApplyOnce(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	receiver := NewLocalReceiver(st, newTestClock(testInstant))
	current := outbox.NewEvent(transition("sample", "application_submitted", "draft", "submitted"), 1)
	var legacy outbox.Event
	requireNoError(t, "legacy fixture", json.Unmarshal([]byte(`{"specversion":"1.0","source":"urn:civiclevy:registry","id":"`+current.ID+`","type":"io.civiclevy.registry.application_submitted","subject":"sample","sequence":1,"time":"2026-12-15T12:00:00Z","data":{"target":"sample","target_kind":"registration-application","action":"application_submitted","revision":1,"previous_state":"draft","next_state":"submitted","changed_fields":["state"]}}`), &legacy))
	for _, step := range []struct {
		name    string
		event   outbox.Event
		version int
	}{
		{"legacy", legacy, 0}, {"builder", current, 1},
	} {
		t.Log(step.name)
		requireEqual(t, "version", step.event.Data.SchemaVersion, step.version)
		requireNoError(t, "receive", receiver.Receive(t.Context(), "local", step.event))
		requireEqual(t, "dedup rows", scalarCount(t, st, "SELECT count(*) FROM delivery_receiver_dedup"), 1)
		ids := appliedEventIDs(t, st)
		requireEqual(t, "effects", len(ids), 1)
		requireEqual(t, "operation", ids[0], current.ID)
	}
}

func TestE16dUnknownVersionAndMalformedPayloadRecordedWithoutChanges(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	c := newTestClock(testInstant)
	receiver := NewLocalReceiver(st, c)
	for _, step := range []struct {
		name    string
		corrupt func(*outbox.TransitionData)
	}{
		{"unknown-version", func(d *outbox.TransitionData) { d.SchemaVersion = 99 }},
		{"malformed-payload", func(d *outbox.TransitionData) { d.Action = "" }},
	} {
		t.Log(step.name)
		event := commitEvent(t, st, transition(step.name, "application_submitted", "draft", "submitted"))
		sender := SenderFunc(func(ctx context.Context, destination string, e outbox.Event) error {
			step.corrupt(&e.Data)
			return receiver.Receive(ctx, destination, e)
		})
		dispatcher := NewDispatcher(st, c, testConfig(), testRegistry(t, map[string]Sender{"local": sender}))
		result, err := dispatcher.DispatchDue(t.Context())
		requireNoError(t, "dispatch", err)
		requireEqual(t, "failed attempts", result.Failed, 1)
		record, found, err := dispatcher.Delivery(t.Context(), "local", event.ID)
		requireNoError(t, "delivery record", err)
		requireTrue(t, "missing record", found)
		requireEqual(t, "recorded error", record.LastError, step.name)
		requireEqual(t, "dedup rows", scalarCount(t, st, "SELECT count(*) FROM delivery_receiver_dedup"), 0)
		requireEqual(t, "effects", len(appliedEventIDs(t, st)), 0)
	}
}

func TestE16dInvalidWireDataIsAnAttemptFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, raw string }{
		{"wrong field type", `{"data":{"schema_id":"TransitionData","schema_version":1,"revision":"bad"}}`},
		{"missing data", `{}`},
		{"null data", `{"data":null}`},
	} {
		var claim claimedEvent
		requireNoError(t, tc.name, claim.decodeEnvelope([]byte(tc.raw)))
		requireTrue(t, "missing data error", claim.payloadError != nil)
		requireEqual(t, "error", claim.payloadError.Error(), "malformed-payload")
	}
}
