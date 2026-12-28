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
	s := storetest.NewRegistryAdmin(t)
	first := sampleTransition()
	second := sampleTransition()
	second.Action = "registration_completed"
	second.PreviousState = "approved"
	second.NextState = "completed"

	err := s.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return appendTwoTransitions(ctx, t, tx, first, second)
	})
	requireNoError(t, "AppendTransition tx", err)
	rows := readStoredEvents(t, s, first.Subject)
	requireEqual(t, "outbox rows", len(rows), 2)
	for i, row := range rows {
		assertStoredEvent(t, i, row, first)
	}
	requireTrue(t, "separate steps reused event id", rows[0].eventID != rows[1].eventID)
	third, err := AppendTransition(t.Context(), s, first)
	requireNoError(t, "AppendTransition after commit", err)
	requireEqual(t, "third sequence", third.Sequence, 3)
}

func appendTwoTransitions(ctx context.Context, t *testing.T, tx pgx.Tx, first, second Transition) error {
	t.Helper()
	e1, err := AppendTransition(ctx, tx, first)
	requireNoError(t, "first append", err)
	e2, err := AppendTransition(ctx, tx, second)
	requireNoError(t, "second append", err)
	requireEqual(t, "first sequence", e1.Sequence, 1)
	requireEqual(t, "second sequence", e2.Sequence, 2)
	return nil
}

func assertStoredEvent(t *testing.T, index int, row storedEvent, first Transition) {
	t.Helper()
	requireEqual(t, "row sequence", row.sequence, index+1)
	requireEqual(t, "row revision", row.revision, first.Revision)
	requireEqual(t, "row spec version", row.specVersion, SpecVersion)
	requireEqual(t, "row source", row.source, Source)
	requireEqual(t, "row subject", row.subject, first.Subject)
	requireTrue(t, "row event time", row.eventTime.Equal(outboxTime))
	var envelope Event
	requireNoError(t, "decode envelope", json.Unmarshal(row.envelope, &envelope))
	requireEqual(t, "envelope id", envelope.ID, row.eventID)
	requireEqual(t, "envelope sequence", envelope.Sequence, row.sequence)
	requireEqual(t, "envelope subject", envelope.Subject, row.subject)
	requireEqual(t, "envelope type", envelope.Type, row.eventType)
	requireEqual(t, "envelope spec version", envelope.SpecVersion, SpecVersion)
	requireEqual(t, "envelope source", envelope.Source, row.source)
	requireTrue(t, "envelope time", envelope.Time.Equal(row.eventTime))
	var data TransitionData
	requireNoError(t, "decode data", json.Unmarshal(row.data, &data))
	requireEqual(t, "data revision", data.Revision, first.Revision)
	requireEqual(t, "data action", data.Action, envelope.Data.Action)
}

func TestAppendTransitionRollsBackWithTransaction(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistryAdmin(t)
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
	s := storetest.NewRegistryAdmin(t)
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

func TestAppendOwnerNoticeIsStableAndIdempotent(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistryAdmin(t)
	req := "typeregstat-e3a-1"
	base := OwnerNotice{
		Request:            req,
		Registration:       "typereg-e3a-1",
		Owner:              "principal-owner",
		TaxType:            "vat",
		Kind:               ActionSuspensionReminder,
		OutstandingPeriods: []string{"vat-2026-11:2026-11-01/2026-11-30"},
		PreviousState:      "pending",
		NextState:          "pending",
		Reason:             "suspension_reminder",
		Actor:              "principal-service",
		Office:             "A",
		RequestID:          "req-e3a-outbox",
		Time:               outboxTime,
	}
	assertOwnerNoticeIdentity(t, req)
	assertOwnerNoticeValidation(t, s, req)
	first := assertOwnerNoticeReminder(t, s, base)
	assertOwnerNoticeCancellation(t, s, base, first)
	assertOwnerNoticeInsertFailure(t, s, base)
}

func assertOwnerNoticeIdentity(t *testing.T, req string) {
	t.Helper()
	if OwnerNoticeEventID(req, ActionSuspensionReminder) == OwnerNoticeEventID(req, ActionSuspensionCancelled) {
		t.Fatal("owner notice event id ignored the notice kind")
	}
	if OwnerNoticeEventID(req, ActionSuspensionReminder) == OwnerNoticeEventID("typeregstat-other", ActionSuspensionReminder) {
		t.Fatal("owner notice event id ignored the request reference")
	}
}

func assertOwnerNoticeValidation(t *testing.T, s *store.Store, req string) {
	t.Helper()
	for i, invalid := range []OwnerNotice{
		{Kind: ActionSuspensionReminder, Owner: "o", Time: outboxTime},
		{Request: req, Owner: "o", Time: outboxTime},
		{Request: req, Kind: ActionSuspensionReminder, Time: outboxTime},
		{Request: req, Kind: ActionSuspensionReminder, Owner: "o"},
	} {
		if _, err := AppendOwnerNotice(t.Context(), s, invalid); err == nil {
			t.Fatalf("invalid owner notice %d = nil error, want error", i)
		}
	}
}

func assertOwnerNoticeReminder(t *testing.T, s *store.Store, base OwnerNotice) Event {
	t.Helper()
	first, err := AppendOwnerNotice(t.Context(), s, base)
	if err != nil {
		t.Fatalf("AppendOwnerNotice reminder: %v", err)
	}
	if first.ID != OwnerNoticeEventID(base.Request, ActionSuspensionReminder) ||
		first.Type != EventType(ActionSuspensionReminder) || first.Sequence != 1 ||
		first.Subject != "type-status-request:"+base.Request || first.Data.Revision != 1 ||
		first.Data.Recipient != base.Owner || first.Data.RequestReference != base.Request ||
		first.Data.RegistrationReference != base.Registration ||
		first.Data.TaxType != base.TaxType || len(first.Data.OutstandingPeriods) != 1 {
		t.Fatalf("owner reminder event = %+v", first)
	}
	again, err := AppendOwnerNotice(t.Context(), s, base)
	if err != nil {
		t.Fatalf("AppendOwnerNotice repeat: %v", err)
	}
	if again.ID != first.ID || len(readStoredEvents(t, s, first.Subject)) != 1 {
		t.Fatal("repeated owner notice duplicated the stored event")
	}
	return first
}

func assertOwnerNoticeCancellation(t *testing.T, s *store.Store, base OwnerNotice, first Event) {
	t.Helper()
	cancel := base
	cancel.Kind = ActionSuspensionCancelled
	cancel.NextState = "cancelled"
	cancel.Revision = 2
	cancel.ChangedFields = []string{"decision_state"}
	second, err := AppendOwnerNotice(t.Context(), s, cancel)
	if err != nil {
		t.Fatalf("AppendOwnerNotice cancellation: %v", err)
	}
	if second.ID == first.ID || second.Sequence != 2 || second.Data.Revision != 2 ||
		second.Data.NextState != "cancelled" {
		t.Fatalf("owner cancellation event = %+v", second)
	}
	if rows := readStoredEvents(t, s, first.Subject); len(rows) != 2 {
		t.Fatalf("owner notice rows = %d, want 2", len(rows))
	}
}

func assertOwnerNoticeInsertFailure(t *testing.T, s *store.Store, base OwnerNotice) {
	t.Helper()
	if _, err := s.Exec(t.Context(), `CREATE FUNCTION fail_e3a_outbox_insert() RETURNS trigger
		LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'forced owner notice failure'; END; $$`); err != nil {
		t.Fatalf("create owner notice failure function: %v", err)
	}
	if _, err := s.Exec(t.Context(), `CREATE TRIGGER fail_e3a_outbox_insert BEFORE INSERT ON domain_events_outbox
		FOR EACH ROW EXECUTE FUNCTION fail_e3a_outbox_insert()`); err != nil {
		t.Fatalf("create owner notice failure trigger: %v", err)
	}
	failing := base
	failing.Request = "typeregstat-e3a-fail"
	if _, err := AppendOwnerNotice(t.Context(), s, failing); err == nil {
		t.Fatal("AppendOwnerNotice with failing insert = nil, want error")
	}
}

func TestAppendSuspensionNoticeIsStableAndIdempotent(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistryAdmin(t)
	caseRef := "suspcase-e3b-1"
	base := SuspensionNotice{
		CaseReference: caseRef,
		Registration:  "typereg-e3b-1",
		TaxType:       "vat",
		Recipient:     "processing_manager",
		Kind:          ActionSuspensionReturnEscalated,
		Reference:     "vat-2026-11",
		Reason:        "unposted_return_over_2_business_days",
		Actor:         "principal-checker",
		Office:        "A",
		RequestID:     "req-e3b-outbox",
		Time:          outboxTime,
	}
	if SuspensionNoticeEventID(caseRef, base.Kind, base.Reference) ==
		SuspensionNoticeEventID(caseRef, base.Kind, "vat-2026-12") {
		t.Fatal("suspension notice event id ignored the reference")
	}
	if SuspensionNoticeEventID(caseRef, base.Kind, base.Reference) ==
		SuspensionNoticeEventID(caseRef, ActionSuspensionExecuted, base.Reference) {
		t.Fatal("suspension notice event id ignored the kind")
	}
	for i, invalid := range []SuspensionNotice{
		{Kind: base.Kind, Recipient: base.Recipient, Time: outboxTime},
		{CaseReference: caseRef, Recipient: base.Recipient, Time: outboxTime},
		{CaseReference: caseRef, Kind: base.Kind, Time: outboxTime},
		{CaseReference: caseRef, Kind: base.Kind, Recipient: base.Recipient},
	} {
		if _, err := AppendSuspensionNotice(t.Context(), s, invalid); err == nil {
			t.Fatalf("invalid suspension notice %d = nil error, want error", i)
		}
	}
	first, err := AppendSuspensionNotice(t.Context(), s, base)
	if err != nil {
		t.Fatalf("AppendSuspensionNotice: %v", err)
	}
	if first.ID != SuspensionNoticeEventID(caseRef, base.Kind, base.Reference) ||
		first.Subject != "suspension-case:"+caseRef+":"+base.Kind+":"+base.Reference ||
		first.Data.Recipient != base.Recipient || first.Data.TaxType != base.TaxType ||
		first.Data.RegistrationReference != base.Registration || first.Data.Purpose != "suspension_case" {
		t.Fatalf("suspension notice event = %+v", first)
	}
	again, err := AppendSuspensionNotice(t.Context(), s, base)
	if err != nil {
		t.Fatalf("AppendSuspensionNotice repeat: %v", err)
	}
	if again.ID != first.ID || len(readStoredEvents(t, s, first.Subject)) != 1 {
		t.Fatal("repeated suspension notice duplicated the stored event")
	}
	executed := base
	executed.Kind = ActionSuspensionExecuted
	executed.Recipient = "principal-owner"
	executed.Reference = ""
	second, err := AppendSuspensionNotice(t.Context(), s, executed)
	if err != nil {
		t.Fatalf("AppendSuspensionNotice executed: %v", err)
	}
	if second.ID == first.ID || second.Subject != "suspension-case:"+caseRef+":"+ActionSuspensionExecuted {
		t.Fatalf("executed suspension notice = %+v", second)
	}
	s.Close()
	if _, err := AppendSuspensionNotice(t.Context(), s, base); err == nil {
		t.Fatal("AppendSuspensionNotice on closed store = nil, want error")
	}
}
