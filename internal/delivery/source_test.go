package delivery

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

const secondSourceName = "second"

type secondEnvelope struct {
	SpecVersion string          `json:"specversion"`
	ID          string          `json:"id"`
	Source      string          `json:"source"`
	Type        string          `json:"type"`
	Subject     string          `json:"subject"`
	Time        time.Time       `json:"time"`
	Sequence    int             `json:"sequence"`
	Revision    int             `json:"revision"`
	Action      string          `json:"action"`
	TargetKind  string          `json:"target_kind"`
	Destination string          `json:"destination,omitempty"`
	Data        json.RawMessage `json:"data"`
}

func decodeSecondEnvelope(raw []byte) (Event, error) {
	var envelope secondEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return Event{}, err
	}
	var payload map[string]any
	if err := json.Unmarshal(envelope.Data, &payload); err != nil {
		return Event{}, err
	}
	return Event{
		SpecVersion: envelope.SpecVersion,
		ID:          envelope.ID,
		Source:      envelope.Source,
		Type:        envelope.Type,
		Subject:     envelope.Subject,
		Time:        envelope.Time,
		Sequence:    envelope.Sequence,
		Data:        envelope.Data,
		Revision:    envelope.Revision,
		Action:      envelope.Action,
		TargetKind:  envelope.TargetKind,
		Destination: envelope.Destination,
	}, nil
}

func secondSource() Source {
	return Source{
		Name:              secondSourceName,
		CloudEventsSource: "urn:civiclevy:second",
		Tables: TableNames{
			Outbox:      "secondary.second_outbox",
			Deliveries:  "secondary.second_event_delivery",
			Attempts:    "secondary.second_event_delivery_attempt",
			DeadLetters: "secondary.second_event_dead_letter",
		},
		Decode: decodeSecondEnvelope,
	}
}

func createSecondSourceTables(t *testing.T, st *store.Store) {
	t.Helper()
	for _, statement := range []string{
		`CREATE SCHEMA secondary`,
		`CREATE TABLE secondary.second_outbox (
			id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
			event_id text NOT NULL UNIQUE,
			specversion text NOT NULL,
			event_type text NOT NULL,
			source text NOT NULL,
			subject text NOT NULL,
			revision integer NOT NULL,
			sequence integer NOT NULL,
			event_time timestamptz NOT NULL,
			data jsonb NOT NULL,
			envelope jsonb NOT NULL,
			published_at timestamptz
		)`,
		`CREATE TABLE secondary.second_event_delivery (
			id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
			destination text NOT NULL,
			event_id text NOT NULL,
			subject text NOT NULL,
			revision integer NOT NULL,
			sequence integer NOT NULL,
			outbox_id bigint NOT NULL,
			state text NOT NULL,
			attempts integer NOT NULL DEFAULT 0,
			next_attempt_at timestamptz,
			lease_owner text NOT NULL DEFAULT '',
			lease_token text NOT NULL DEFAULT '',
			lease_expires_at timestamptz,
			last_error text NOT NULL DEFAULT '',
			acknowledged_at timestamptz,
			dead_lettered_at timestamptz,
			created_at timestamptz NOT NULL,
			updated_at timestamptz NOT NULL,
			UNIQUE (destination, event_id)
		)`,
		`CREATE TABLE secondary.second_event_delivery_attempt (
			id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
			delivery_id bigint NOT NULL,
			destination text NOT NULL,
			event_id text NOT NULL,
			attempt_number integer NOT NULL,
			outcome text NOT NULL,
			error text NOT NULL DEFAULT '',
			attempted_at timestamptz NOT NULL,
			next_attempt_at timestamptz,
			UNIQUE (delivery_id, attempt_number)
		)`,
		`CREATE TABLE secondary.second_event_dead_letter (
			id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
			delivery_id bigint NOT NULL,
			destination text NOT NULL,
			event_id text NOT NULL,
			subject text NOT NULL,
			revision integer NOT NULL,
			sequence integer NOT NULL,
			attempts integer NOT NULL,
			last_error text NOT NULL DEFAULT '',
			dead_lettered_at timestamptz NOT NULL,
			recovered_at timestamptz,
			recovery_action text NOT NULL DEFAULT ''
		)`,
	} {
		if _, err := st.Exec(t.Context(), statement); err != nil {
			t.Fatalf("create second source table: %v", err)
		}
	}
}

func commitSecondEvent(t *testing.T, st *store.Store, envelope secondEnvelope) {
	t.Helper()
	rawEnvelope, err := json.Marshal(envelope)
	if err != nil {
		t.Fatalf("encode second envelope: %v", err)
	}
	if _, err := st.Exec(t.Context(),
		`INSERT INTO secondary.second_outbox
		 (event_id, specversion, event_type, source, subject, revision, sequence,
		  event_time, data, envelope)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		envelope.ID, envelope.SpecVersion, envelope.Type, envelope.Source,
		envelope.Subject, envelope.Revision, envelope.Sequence, envelope.Time,
		string(envelope.Data), string(rawEnvelope)); err != nil {
		t.Fatalf("commit second source event: %v", err)
	}
}

func TestSecondOutboxSourceDeliversOnlyToItsSubscribersOnce(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistryAdmin(t)
	createSecondSourceTables(t, st)
	c := newTestClock(testInstant)
	registry := NewRegistry()

	var registryReceived []string
	var secondReceived []Event
	var projectedReceived []Event
	var mu sync.Mutex
	registerDestination(t, registry, Destination{
		ID: "registry-only",
		Subscriptions: []Subscription{
			{Source: "registry", EventType: outbox.EventType("*")},
		},
		Grant: auth.Principal{Fields: []string{"*"}},
		Sender: SenderFunc(func(_ context.Context, _ string, event outbox.Event) error {
			mu.Lock()
			registryReceived = append(registryReceived, event.ID)
			mu.Unlock()
			return nil
		}),
	})
	registerDestination(t, registry, Destination{
		ID: "second-only",
		Subscriptions: []Subscription{
			{Source: secondSourceName, EventType: "*"},
		},
		Grant: auth.Principal{Fields: []string{"*"}},
		EventSender: EventSenderFunc(func(_ context.Context, _ string, event Event) error {
			mu.Lock()
			secondReceived = append(secondReceived, event)
			mu.Unlock()
			return nil
		}),
	})
	registerDestination(t, registry, Destination{
		ID: "second-projected",
		Subscriptions: []Subscription{
			{Source: secondSourceName, EventType: "*"},
		},
		Grant: auth.Principal{Fields: []string{"/message"}},
		EventSender: EventSenderFunc(func(_ context.Context, _ string, event Event) error {
			mu.Lock()
			projectedReceived = append(projectedReceived, event)
			mu.Unlock()
			return nil
		}),
	})
	dispatcher := NewDispatcher(st, c, testConfig(), registry,
		WithSource(RegistrySource()), WithSource(secondSource()))

	registryEvent := commitEvent(t, st, transition(
		"source-subject-registry", "application_submitted", "draft", "submitted"))
	secondEvent := secondEnvelope{
		SpecVersion: "1.0",
		ID:          "second-evt-1",
		Source:      "urn:civiclevy:second",
		Type:        "io.civiclevy.second.notice",
		Subject:     "source-subject-second",
		Time:        testInstant,
		Sequence:    1,
		Revision:    1,
		Action:      "second_notice",
		TargetKind:  "taxpayer",
		Data:        json.RawMessage(`{"message":"from-second","secret":"hidden"}`),
	}
	commitSecondEvent(t, st, secondEvent)

	result, err := dispatcher.DispatchDue(t.Context())
	requireNoError(t, "first DispatchDue", err)
	requireEqual(t, "first acknowledged", result.Acknowledged, 3)
	requireEqual(t, "first failed", result.Failed, 0)

	mu.Lock()
	registryIDs := append([]string(nil), registryReceived...)
	secondEvents := append([]Event(nil), secondReceived...)
	projectedEvents := append([]Event(nil), projectedReceived...)
	mu.Unlock()
	requireEqual(t, "registry delivery count", len(registryIDs), 1)
	requireEqual(t, "registry delivery event", registryIDs[0], registryEvent.ID)
	requireEqual(t, "second delivery count", len(secondEvents), 1)
	requireEqual(t, "second delivery event", secondEvents[0].ID, secondEvent.ID)
	requireEqual(t, "second delivery source", secondEvents[0].Source, secondEvent.Source)
	var gotPayload, wantPayload map[string]any
	requireNoError(t, "decode delivered data", json.Unmarshal(secondEvents[0].Data, &gotPayload))
	requireNoError(t, "decode expected data", json.Unmarshal(secondEvent.Data, &wantPayload))
	requireTrue(t, "second delivery data", reflect.DeepEqual(gotPayload, wantPayload))
	requireEqual(t, "projected delivery count", len(projectedEvents), 1)
	var projectedPayload map[string]any
	requireNoError(t, "decode projected data", json.Unmarshal(projectedEvents[0].Data, &projectedPayload))
	requireTrue(t, "projected data", reflect.DeepEqual(projectedPayload, map[string]any{"message": "from-second"}))

	_, err = dispatcher.DispatchDue(t.Context())
	requireNoError(t, "second DispatchDue", err)
	mu.Lock()
	requireEqual(t, "registry not redelivered", len(registryReceived), 1)
	requireEqual(t, "second not redelivered", len(secondReceived), 1)
	requireEqual(t, "projected not redelivered", len(projectedReceived), 1)
	mu.Unlock()
	requireEqual(t, "registry source delivery rows", scalarCount(t, st,
		`SELECT count(*) FROM event_delivery`), 1)
	requireEqual(t, "second source delivery rows", scalarCount(t, st,
		`SELECT count(*) FROM secondary.second_event_delivery`), 2)
	record, found, err := dispatcher.Delivery(t.Context(), "second-only", secondEvent.ID)
	requireNoError(t, "second delivery lookup", err)
	requireTrue(t, "second delivery found", found)
	requireEqual(t, "second delivery state", record.State, StateAcknowledged)

	bad := secondEvent
	bad.ID = "second-evt-wrong-source"
	bad.Source = outbox.Source
	commitSecondEvent(t, st, bad)
	_, err = dispatcher.DispatchDue(t.Context())
	if err == nil || !strings.Contains(err.Error(), "does not match source") {
		t.Fatalf("wrong source DispatchDue = %v, want source mismatch error", err)
	}
}

func TestSourceConfigurationValidation(t *testing.T) {
	t.Parallel()
	valid := secondSource()
	invalid := []struct {
		name   string
		mutate func(*Source)
		want   string
	}{
		{"missing name", func(s *Source) { s.Name = "" }, "source name is required"},
		{"ambiguous name", func(s *Source) { s.Name = "second:1" }, "source name"},
		{"missing source value", func(s *Source) { s.CloudEventsSource = "" }, "cloud events source is required"},
		{"missing decoder", func(s *Source) { s.Decode = nil }, "envelope decoder is required"},
		{"missing outbox table", func(s *Source) { s.Tables.Outbox = "" }, "outbox table"},
		{"bad deliveries table", func(s *Source) { s.Tables.Deliveries = "bad-name" }, "deliveries table"},
		{"bad attempts table", func(s *Source) { s.Tables.Attempts = "a.b.c" }, "attempts table"},
		{"bad dead letters table", func(s *Source) { s.Tables.DeadLetters = "x;drop" }, "dead letters table"},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			candidate := valid
			tc.mutate(&candidate)
			if _, err := bindSource(candidate); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("bindSource(%s) = %v, want containing %q", tc.name, err, tc.want)
			}
		})
	}
	duplicate := NewDispatcher(nil, nil, Config{}, nil,
		WithSource(valid), WithSource(valid))
	if duplicate.sourceErr == nil || !strings.Contains(duplicate.sourceErr.Error(), "already registered") {
		t.Fatalf("duplicate source error = %v, want already registered", duplicate.sourceErr)
	}
	invalidDispatcher := NewDispatcher(nil, nil, Config{}, nil,
		WithSource(Source{Name: "broken"}))
	if invalidDispatcher.sourceErr == nil {
		t.Fatal("invalid source error = nil, want validation error")
	}
}

func TestSourceFailureDoesNotStrandHealthyDeliveries(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"unavailable", "destination", "claim", "envelope"} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			st := storetest.NewRegistryAdmin(t)
			healthy := commitEvent(t, st, transition("healthy", "application_submitted", "draft", "submitted"))
			bad := secondSource()
			want := secondSourceName
			switch fault {
			case "unavailable":
				bad.Store = storetest.NewRegistryAdmin(t)
				bad.Store.Close()
			case "destination":
				createSecondSourceTables(t, st)
				commitSecondEvent(t, st, secondEnvelope{ID: "bad-route", Type: outbox.TaskEventType,
					Data: json.RawMessage(`{"destination":"missing"}`), Time: testInstant})
				want = "bad-route"
			case "claim":
				createSecondSourceTables(t, st)
				commitSecondEvent(t, st, secondEnvelope{ID: "bad-claim", Type: "io.civiclevy.second.notice",
					Subject: "secondary", Data: json.RawMessage(`{}`), Time: testInstant})
				createFailTrigger(t, st, bad.Tables.Deliveries, "UPDATE", "reject_claim")
				want = "forced failure"
			case "envelope":
				createSecondSourceTables(t, st)
				corrupt := commitEvent(t, st, transition("corrupt", "application_submitted", "draft", "submitted"))
				if _, err := st.Exec(t.Context(), `UPDATE domain_events_outbox SET envelope='123' WHERE event_id=$1`, corrupt.ID); err != nil {
					t.Fatal(err)
				}
				want = corrupt.ID
			}
			registry := testRegistry(t, map[string]Sender{"local": SenderFunc(func(context.Context, string, outbox.Event) error { return nil })})
			d := NewDispatcher(st, newTestClock(testInstant), testConfig(), registry, WithSource(RegistrySource()), WithSource(bad))
			got, err := d.DispatchDue(t.Context())
			ack := slices.ContainsFunc(got.Deliveries, func(o Outcome) bool { return o.EventID == healthy.ID && o.Outcome == OutcomeAcknowledged })
			if fault == "envelope" && (got.Failed != 1 || !slices.ContainsFunc(got.Deliveries, func(o Outcome) bool { return o.EventID == want && o.Outcome == OutcomeFailed })) {
				t.Fatalf("corrupt envelope escaped retry accounting: %+v", got)
			}
			if err == nil || !strings.Contains(err.Error(), want) || got.Acknowledged != 1 || !ack {
				t.Fatalf("dispatch = %+v, %v, want healthy acknowledgement and error identifying %s", got, err, want)
			}
		})
	}
}

// Lease tests stop between the materialization and claim phases of a poll.
func (d *Dispatcher) materialize(ctx context.Context, now time.Time) error {
	names := d.registry.Names()
	if len(names) == 0 {
		return nil
	}
	for i := range d.sources {
		if _, err := d.prepareSource(ctx, &d.sources[i], now, names); err != nil {
			return err
		}
	}
	return nil
}

func (d *Dispatcher) claimReady(ctx context.Context) ([]claimedEvent, error) {
	return d.claimReadyFor(ctx, &d.sources[0], d.registry.Names())
}
