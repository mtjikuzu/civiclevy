package wiring

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/registration"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

var filingInboxInstant = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

func buildFilingDispatcher(t *testing.T, registry, filingStore *store.Store, env map[string]string) *delivery.Dispatcher {
	t.Helper()
	dispatcher, err := buildEventDeliveryWithFiling(registry, filingStore, clock.NewFixedClock(filingInboxInstant),
		func(key string) string { return env[key] }, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("build event delivery: %v", err)
	}
	return dispatcher
}

func filingInboxRows(t *testing.T, filingStore *store.Store) int {
	t.Helper()
	var count int
	if err := filingStore.QueryRow(t.Context(), `SELECT count(*) FROM inbox_event`).Scan(&count); err != nil {
		t.Fatalf("count inbox_event: %v", err)
	}
	return count
}

func appendTransitionEvent(t *testing.T, registry *store.Store, transition outbox.Transition) outbox.Event {
	t.Helper()
	var event outbox.Event
	err := registry.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var appendErr error
		event, appendErr = outbox.AppendTransition(ctx, tx, transition)
		return appendErr
	})
	if err != nil {
		t.Fatalf("append transition event: %v", err)
	}
	return event
}

func TestFilingInboxOnProductionWiring(t *testing.T) {
	t.Parallel()
	_, registry, filingStore := openModuleStores(t)
	assertUnsubscribedEventDeliversNothing(t, registry, filingStore)
	assertBadEventsDeadLetterDistinctly(t, registry, filingStore)
	assertFourSubscribedEventsRecordedOnce(t, registry, filingStore)
	assertRepeatedDeliveryAppliesOnce(t, filingStore)
}

func assertUnsubscribedEventDeliversNothing(t *testing.T, registry, filingStore *store.Store) {
	t.Helper()
	dispatcher := buildFilingDispatcher(t, registry, filingStore, nil)
	event := appendTransitionEvent(t, registry, outbox.Transition{
		Subject: "app-unsubscribed", TargetKind: "registration-application", Revision: 1,
		Action: "application_submitted", PreviousState: "draft", NextState: "submitted",
		ChangedFields: []string{"state"}, Time: filingInboxInstant,
	})
	if _, err := dispatcher.DispatchDue(t.Context()); err != nil {
		t.Fatalf("DispatchDue: %v", err)
	}
	if _, found, err := dispatcher.Delivery(t.Context(), filing.Destination, event.ID); err != nil || found {
		t.Fatalf("unsubscribed filing delivery found=%v err=%v, want none", found, err)
	}
	if got := filingInboxRows(t, filingStore); got != 0 {
		t.Fatalf("inbox_event rows for unsubscribed event = %d, want 0", got)
	}
}

func assertBadEventsDeadLetterDistinctly(t *testing.T, registry, filingStore *store.Store) {
	t.Helper()
	dispatcher := buildFilingDispatcher(t, registry, filingStore, map[string]string{
		"CIVICLEVY_DELIVERY_MAX_ATTEMPTS": "1",
	})
	unknown := insertRawRegistryEvent(t, registry, rawRegistryEvent{
		ID: "evt-filing-version-99", Type: filing.EventTypeFilingRegistrationStart,
		Subject: "filing-registration:typereg-version-99",
		Data:    map[string]any{"schema_id": "TransitionData", "schema_version": 99},
	})
	malformed := insertRawRegistryEvent(t, registry, rawRegistryEvent{
		ID: "evt-filing-malformed-1", Type: filing.EventTypeFilingRegistrationStart,
		Subject: "filing-registration:typereg-malformed-1",
		Data: map[string]any{
			"schema_id": "TransitionData", "schema_version": 1,
			"action": "filing_registration_start", "target": "taxpayer-bad",
			"target_kind": "taxpayer", "revision": 1,
			"previous_state": "pending", "next_state": "scheduled",
			"changed_fields":         []string{"effective_date"},
			"registration_reference": "typereg-bad",
			"taxpayer_reference":     "taxpayer-bad",
			"tax_type":               "vat",
			"destination":            "filing",
		},
	})
	result, err := dispatcher.DispatchDue(t.Context())
	if err != nil {
		t.Fatalf("DispatchDue: %v", err)
	}
	if result.DeadLettered < 2 {
		t.Fatalf("DispatchDue result = %+v, want both Filing events dead-lettered", result)
	}
	letters, err := dispatcher.ListDeadLetters(t.Context(), filing.Destination)
	if err != nil {
		t.Fatalf("list dead letters: %v", err)
	}
	byEvent := map[string]delivery.DeadLetter{}
	for _, letter := range letters {
		byEvent[letter.EventID] = letter
	}
	versionLetter, found := byEvent[unknown]
	if !found || versionLetter.LastError != "unknown-version" {
		t.Fatalf("version 99 dead letter = %+v found=%v", versionLetter, found)
	}
	payloadLetter, found := byEvent[malformed]
	if !found || !strings.Contains(payloadLetter.LastError, "malformed-payload") {
		t.Fatalf("malformed v1 dead letter = %+v found=%v", payloadLetter, found)
	}
	if versionLetter.LastError == payloadLetter.LastError {
		t.Fatalf("dead letter errors are not distinct: %q", versionLetter.LastError)
	}
	for _, eventID := range []string{unknown, malformed} {
		record, found, err := dispatcher.Delivery(t.Context(), filing.Destination, eventID)
		if err != nil || !found || record.State != delivery.StateDeadLettered {
			t.Fatalf("filing delivery %s = %+v found=%v err=%v", eventID, record, found, err)
		}
	}
	if got := filingInboxRows(t, filingStore); got != 0 {
		t.Fatalf("inbox_event rows after dead letters = %d, want 0", got)
	}
}

func assertFourSubscribedEventsRecordedOnce(t *testing.T, registry, filingStore *store.Store) {
	t.Helper()
	dispatcher := buildFilingDispatcher(t, registry, filingStore, nil)
	start, err := outbox.AppendFilingRegistrationStart(t.Context(), registry, outbox.FilingRegistrationStartNotice{
		Registration: "typereg-start", Taxpayer: "taxpayer-start", TaxType: "vat",
		EffectiveDate: "2026-12-15", FilingCadence: "monthly", Time: filingInboxInstant,
	})
	if err != nil {
		t.Fatalf("append filing start: %v", err)
	}
	events := []outbox.Event{
		start,
		appendTransitionEvent(t, registry, outbox.Transition{
			Subject: "typereg-start", TargetKind: "type-registration", Revision: 2,
			Action:        registration.ActionTypeRegistrationActivated,
			PreviousState: "approved", NextState: "active", ChangedFields: []string{"state"},
			Time: filingInboxInstant,
		}),
		appendTransitionEvent(t, registry, outbox.Transition{
			Subject: "party-owner", TargetKind: "party", Revision: 2,
			Action: "account_bound", PreviousState: "unbound", NextState: "bound",
			ChangedFields: []string{"owner"}, Time: filingInboxInstant,
		}),
		appendTransitionEvent(t, registry, outbox.Transition{
			Subject: "typereg-start", TargetKind: "type-registration", Revision: 3,
			DetailChange: &outbox.DetailChange{
				EffectiveDate: "2026-12-15", Version: 2, CorrectsVersion: 1,
			},
			Action: "details_approved", PreviousState: "pending", NextState: "approved",
			ChangedFields: []string{"details"}, Time: filingInboxInstant,
		}),
	}
	if _, err := dispatcher.DispatchDue(t.Context()); err != nil {
		t.Fatalf("DispatchDue: %v", err)
	}
	for _, event := range events {
		record, found, err := dispatcher.Delivery(t.Context(), filing.Destination, event.ID)
		if err != nil || !found || record.State != delivery.StateAcknowledged {
			t.Fatalf("filing delivery for %s = %+v found=%v err=%v", event.Type, record, found, err)
		}
	}
	if got := filingInboxRows(t, filingStore); got != len(events) {
		t.Fatalf("inbox_event rows = %d, want %d", got, len(events))
	}
	if _, err := dispatcher.DispatchDue(t.Context()); err != nil {
		t.Fatalf("second DispatchDue: %v", err)
	}
	if got := filingInboxRows(t, filingStore); got != len(events) {
		t.Fatalf("inbox_event rows after second poll = %d, want %d", got, len(events))
	}
}

func assertRepeatedDeliveryAppliesOnce(t *testing.T, filingStore *store.Store) {
	t.Helper()
	var applied atomic.Int32
	inbox := filing.NewInbox(filingStore, clock.NewFixedClock(filingInboxInstant), filing.WithInboxApply(
		func(context.Context, pgx.Tx, filing.Event) error {
			applied.Add(1)
			return nil
		}))
	data, err := json.Marshal(map[string]any{
		"schema_id": "TransitionData", "schema_version": 1,
		"action": "filing_registration_start", "target": "taxpayer-1",
		"target_kind": "taxpayer", "revision": 1,
		"previous_state": "pending", "next_state": "scheduled",
		"changed_fields":         []string{"effective_date"},
		"registration_reference": "typereg-1",
		"taxpayer_reference":     "taxpayer-1",
		"tax_type":               "vat",
		"effective_date":         "2026-12-15",
	})
	if err != nil {
		t.Fatalf("encode inbox event payload: %v", err)
	}
	event := filing.Event{
		ID: "evt-wiring-inbox-1", Source: "urn:civiclevy:registry",
		Type:    filing.EventTypeFilingRegistrationStart,
		Subject: "filing-registration:typereg-1",
		Time:    filingInboxInstant, Data: data,
	}
	for range 3 {
		if err := inbox.Receive(t.Context(), filing.Destination, event); err != nil {
			t.Fatalf("Receive: %v", err)
		}
	}
	if got := filingInboxRows(t, filingStore); got != 5 {
		t.Fatalf("inbox_event rows after three deliveries = %d, want 5", got)
	}
	if got := applied.Load(); got != 1 {
		t.Fatalf("apply calls after three deliveries = %d, want 1", got)
	}
	applyErr := errors.New("apply failed")
	failing := filing.NewInbox(filingStore, clock.NewFixedClock(filingInboxInstant), filing.WithInboxApply(
		func(context.Context, pgx.Tx, filing.Event) error {
			return applyErr
		}))
	failed := event
	failed.ID = "evt-wiring-inbox-2"
	if err := failing.Receive(t.Context(), filing.Destination, failed); !errors.Is(err, applyErr) {
		t.Fatalf("failed apply error = %v, want apply sentinel", err)
	}
	if got := filingInboxRows(t, filingStore); got != 5 {
		t.Fatalf("inbox_event rows after failed apply = %d, want 5", got)
	}
	if err := inbox.Receive(t.Context(), filing.Destination, failed); err != nil {
		t.Fatalf("Receive after failed apply: %v", err)
	}
	if got := filingInboxRows(t, filingStore); got != 6 {
		t.Fatalf("inbox_event rows after retry = %d, want 6", got)
	}
}

type rawRegistryEvent struct {
	ID, Type, Subject string
	Data              map[string]any
}

func insertRawRegistryEvent(t *testing.T, st *store.Store, event rawRegistryEvent) string {
	t.Helper()
	data, err := json.Marshal(event.Data)
	if err != nil {
		t.Fatalf("encode raw event data: %v", err)
	}
	envelope, err := json.Marshal(map[string]any{
		"specversion": "1.0",
		"id":          event.ID,
		"source":      "urn:civiclevy:registry",
		"type":        event.Type,
		"subject":     event.Subject,
		"time":        filingInboxInstant,
		"sequence":    1,
		"data":        event.Data,
	})
	if err != nil {
		t.Fatalf("encode raw event envelope: %v", err)
	}
	if _, err := st.Exec(t.Context(),
		`INSERT INTO domain_events_outbox
		 (event_id, specversion, event_type, source, subject, revision, sequence,
		  event_time, data, envelope)
		 VALUES ($1, '1.0', $2, 'urn:civiclevy:registry', $3, 1, 1, $4, $5, $6)`,
		event.ID, event.Type, event.Subject, filingInboxInstant, string(data), string(envelope),
	); err != nil {
		t.Fatalf("insert raw event: %v", err)
	}
	return event.ID
}

func TestFilingInboxReceivesAssignmentEvents(t *testing.T) {
	t.Parallel()
	_, registry, filingStore := openModuleStores(t)
	dispatcher := buildFilingDispatcher(t, registry, filingStore, nil)
	events := []struct {
		eventType, action string
		extra             map[string]any
	}{
		{filing.EventTypeOfficeAssigned, "office_assigned", map[string]any{
			"office": "B", "segment": "large", "previous_segment": "small",
			"taxpayer_reference": "taxpayer-1",
		}},
		{filing.EventTypeTransferAccepted, "transfer_accepted", map[string]any{
			"office": "B", "segment": "large", "taxpayer_reference": "taxpayer-1",
		}},
		{filing.EventTypeSegmentationRecorded, "segmentation_recorded", map[string]any{
			"office": "A", "segment": "small", "taxpayer_reference": "taxpayer-1",
		}},
		{filing.EventTypeAnnualSegmentation, "annual_segmentation", map[string]any{
			"office": "A", "segment": "small", "taxpayer_reference": "taxpayer-1",
		}},
		{filing.EventTypeTransferSegmentChanged, "transfer_segment_changed", map[string]any{
			"office": "A", "segment": "small", "taxpayer_reference": "taxpayer-1",
		}},
	}
	for i, item := range events {
		subject := fmt.Sprintf("party-assignment-%d", i)
		data := map[string]any{
			"schema_id": "TransitionData", "schema_version": 1,
			"action": item.action, "target": subject, "target_kind": "party",
			"revision": 1, "previous_state": "A", "next_state": "B",
			"changed_fields": []string{"office", "segment"},
			"effective_date": "2027-01-15",
		}
		for key, value := range item.extra {
			data[key] = value
		}
		insertRawRegistryEvent(t, registry, rawRegistryEvent{
			ID:      fmt.Sprintf("evt-filing-assignment-%d", i),
			Type:    item.eventType,
			Subject: subject,
			Data:    data,
		})
	}
	if _, err := dispatcher.DispatchDue(t.Context()); err != nil {
		t.Fatalf("DispatchDue: %v", err)
	}
	if got := filingInboxRows(t, filingStore); got != len(events) {
		t.Fatalf("inbox_event rows after assignment events = %d, want %d", got, len(events))
	}
}
