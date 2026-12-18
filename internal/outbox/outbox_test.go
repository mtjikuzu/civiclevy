package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

var outboxTime = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

func sampleTransition() Transition {
	return Transition{
		Subject:              "draft-e1a",
		TargetKind:           "registration-application",
		Revision:             1,
		Action:               "application_approved",
		PreviousState:        "submitted",
		NextState:            "approved",
		ChangedFields:        []string{"state"},
		Actor:                "principal-checker-a",
		Office:               "A",
		Outcome:              "success",
		Reason:               "clear",
		Purpose:              "registration_decision",
		BasisReference:       "basis-e1a",
		Channel:              "staff",
		CorrelationReference: "req-e1a",
		Time:                 outboxTime,
	}
}

func TestEventIDDeterministicAndStepDistinct(t *testing.T) {
	t.Parallel()
	first := EventID("draft-1", 2, 1, "application_approved", "submitted", "approved")
	same := EventID("draft-1", 2, 1, "application_approved", "submitted", "approved")
	if first == "" || !strings.HasPrefix(first, "evt-") || len(first) != len("evt-")+64 {
		t.Fatalf("event id format = %q", first)
	}
	if first != same {
		t.Fatalf("same transition id = %q, want %q", same, first)
	}
	different := []string{
		EventID("draft-2", 2, 1, "application_approved", "submitted", "approved"),
		EventID("draft-1", 3, 1, "application_approved", "submitted", "approved"),
		EventID("draft-1", 2, 2, "application_approved", "submitted", "approved"),
		EventID("draft-1", 2, 1, "registration_completed", "approved", "completed"),
		EventID("draft-1", 2, 1, "application_approved", "held", "approved"),
		EventID("draft-1", 2, 1, "application_approved", "submitted", "completed"),
	}
	for _, id := range different {
		if id == first {
			t.Fatalf("changed transition identity reused id %q", id)
		}
	}
}

func TestNewEventBuildsVersionedCloudEventEnvelope(t *testing.T) {
	t.Parallel()
	transition := sampleTransition()
	event := NewEvent(transition, 2)
	if event.SpecVersion != "1.0" {
		t.Fatalf("specversion = %q, want 1.0", event.SpecVersion)
	}
	if event.Source != Source || event.Subject != transition.Subject {
		t.Fatalf("source/subject = %q/%q", event.Source, event.Subject)
	}
	if event.Type != EventType(transition.Action) || event.Type != "io.civiclevy.registry.application_approved" {
		t.Fatalf("type = %q", event.Type)
	}
	if event.ID != EventID(transition.Subject, transition.Revision, 2, transition.Action,
		transition.PreviousState, transition.NextState) {
		t.Fatalf("id = %q", event.ID)
	}
	if !event.Time.Equal(outboxTime) || event.Sequence != 2 {
		t.Fatalf("time/sequence = %v/%d", event.Time, event.Sequence)
	}
	if event.Data.Target != transition.Subject || event.Data.Revision != transition.Revision ||
		event.Data.Action != transition.Action || event.Data.PreviousState != transition.PreviousState ||
		event.Data.NextState != transition.NextState || event.Data.Actor != transition.Actor ||
		event.Data.Office != transition.Office || event.Data.Channel != transition.Channel ||
		event.Data.CorrelationReference != transition.CorrelationReference || event.Data.Reason != transition.Reason {
		t.Fatalf("event data = %+v", event.Data)
	}
	if len(event.Data.ChangedFields) != 1 || event.Data.ChangedFields[0] != "state" {
		t.Fatalf("changed fields = %v", event.Data.ChangedFields)
	}
	transition.ChangedFields = nil
	if fields := NewEvent(transition, 1).Data.ChangedFields; fields == nil || len(fields) != 0 {
		t.Fatalf("nil changed fields = %#v, want empty non-nil", fields)
	}
}

type storedEvent struct {
	eventID, specVersion, eventType, source, subject string
	revision, sequence                               int
	eventTime                                        time.Time
	data, envelope                                   []byte
}

func readStoredEvents(t *testing.T, s *store.Store, subject string) []storedEvent {
	t.Helper()
	rows, err := s.Query(t.Context(),
		`SELECT event_id, specversion, event_type, source, subject, revision, sequence,
		        event_time, data, envelope
		 FROM domain_events_outbox WHERE subject = $1
		 ORDER BY revision, sequence`, subject)
	if err != nil {
		t.Fatalf("query outbox: %v", err)
	}
	defer rows.Close()
	out := make([]storedEvent, 0)
	for rows.Next() {
		var e storedEvent
		if err := rows.Scan(&e.eventID, &e.specVersion, &e.eventType, &e.source, &e.subject,
			&e.revision, &e.sequence, &e.eventTime, &e.data, &e.envelope); err != nil {
			t.Fatalf("scan outbox: %v", err)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate outbox: %v", err)
	}
	return out
}

func TestAppendTransitionStoresSequencedEventsInOneTransaction(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	first := sampleTransition()
	second := sampleTransition()
	second.Action = "registration_completed"
	second.PreviousState = "approved"
	second.NextState = "completed"

	err := s.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		e1, err := AppendTransition(ctx, tx, first)
		if err != nil {
			return err
		}
		e2, err := AppendTransition(ctx, tx, second)
		if err != nil {
			return err
		}
		if e1.Sequence != 1 || e2.Sequence != 2 {
			t.Fatalf("sequences = %d/%d, want 1/2", e1.Sequence, e2.Sequence)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("AppendTransition tx: %v", err)
	}

	rows := readStoredEvents(t, s, first.Subject)
	if len(rows) != 2 {
		t.Fatalf("outbox rows = %d, want 2", len(rows))
	}
	for i, row := range rows {
		if row.sequence != i+1 || row.revision != first.Revision {
			t.Fatalf("row[%d] sequence/revision = %d/%d", i, row.sequence, row.revision)
		}
		if row.specVersion != SpecVersion || row.source != Source || row.subject != first.Subject {
			t.Fatalf("row[%d] envelope columns = %+v", i, row)
		}
		if !row.eventTime.Equal(outboxTime) {
			t.Fatalf("row[%d] event_time = %v", i, row.eventTime)
		}
		var envelope Event
		if err := json.Unmarshal(row.envelope, &envelope); err != nil {
			t.Fatalf("decode envelope: %v", err)
		}
		if envelope.ID != row.eventID || envelope.Sequence != row.sequence ||
			envelope.Subject != row.subject || envelope.Type != row.eventType ||
			envelope.SpecVersion != SpecVersion || envelope.Source != row.source ||
			!envelope.Time.Equal(row.eventTime) {
			t.Fatalf("row[%d] envelope mismatch: %+v vs %+v", i, envelope, row)
		}
		var data TransitionData
		if err := json.Unmarshal(row.data, &data); err != nil {
			t.Fatalf("decode data: %v", err)
		}
		if data.Revision != first.Revision || data.Action != envelope.Data.Action {
			t.Fatalf("row[%d] data mismatch: %+v", i, data)
		}
	}
	if rows[0].eventID == rows[1].eventID {
		t.Fatal("separate steps in one revision reused event id")
	}

	third, err := AppendTransition(t.Context(), s, first)
	if err != nil {
		t.Fatalf("AppendTransition after commit: %v", err)
	}
	if third.Sequence != 3 {
		t.Fatalf("third sequence = %d, want 3", third.Sequence)
	}
}

func TestAppendTransitionRollsBackWithTransaction(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	err := s.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := AppendTransition(ctx, tx, sampleTransition()); err != nil {
			return err
		}
		return errors.New("forced rollback")
	})
	if err == nil {
		t.Fatal("WithTx = nil, want forced rollback error")
	}
	if rows := readStoredEvents(t, s, sampleTransition().Subject); len(rows) != 0 {
		t.Fatalf("outbox rows after rollback = %d, want 0", len(rows))
	}
}

func TestAppendTransitionRejectsInvalidAndStoreErrors(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	invalid := []Transition{
		{Revision: 1, Action: "a", PreviousState: "p", NextState: "n", Time: outboxTime},
		{Subject: "s", Revision: -1, Action: "a", PreviousState: "p", NextState: "n", Time: outboxTime},
		{Subject: "s", Revision: 1, PreviousState: "p", NextState: "n", Time: outboxTime},
		{Subject: "s", Revision: 1, Action: "a", NextState: "n", Time: outboxTime},
		{Subject: "s", Revision: 1, Action: "a", PreviousState: "p", Time: outboxTime},
		{Subject: "s", Revision: 1, Action: "a", PreviousState: "p", NextState: "n"},
	}
	for i, transition := range invalid {
		if _, err := AppendTransition(t.Context(), s, transition); err == nil {
			t.Fatalf("invalid transition %d = nil error, want error", i)
		}
	}

	_, err := s.Exec(t.Context(), `CREATE FUNCTION fail_e1a_outbox_insert() RETURNS trigger
		LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'forced outbox failure'; END; $$`)
	if err != nil {
		t.Fatalf("create outbox failure function: %v", err)
	}
	_, err = s.Exec(t.Context(), `CREATE TRIGGER fail_e1a_outbox_insert BEFORE INSERT ON domain_events_outbox
		FOR EACH ROW EXECUTE FUNCTION fail_e1a_outbox_insert()`)
	if err != nil {
		t.Fatalf("create outbox failure trigger: %v", err)
	}
	if _, err := AppendTransition(t.Context(), s, sampleTransition()); err == nil {
		t.Fatal("AppendTransition with failing insert = nil, want error")
	}

	s.Close()
	if _, err := AppendTransition(t.Context(), s, sampleTransition()); err == nil {
		t.Fatal("AppendTransition on closed store = nil, want error")
	}
}
