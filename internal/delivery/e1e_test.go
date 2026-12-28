package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func allowedGrant() auth.Principal {
	return auth.Principal{Fields: []string{"*"}}
}

func registerDestination(t *testing.T, registry *Registry, destination Destination) {
	t.Helper()
	if err := registry.Register(destination); err != nil {
		t.Fatalf("register destination %s: %v", destination.ID, err)
	}
}

type delayRecorder struct {
	mu     sync.Mutex
	online bool
	events []outbox.Event
}

func (r *delayRecorder) Send(_ context.Context, _ string, event outbox.Event) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.online {
		return errors.New("destination offline")
	}
	r.events = append(r.events, event)
	return nil
}

func (r *delayRecorder) setOnline(online bool) {
	r.mu.Lock()
	r.online = online
	r.mu.Unlock()
}

func (r *delayRecorder) snapshot() []outbox.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]outbox.Event(nil), r.events...)
}

func eventIDs(events []outbox.Event) []string {
	ids := make([]string, 0, len(events))
	for _, event := range events {
		ids = append(ids, event.ID)
	}
	return ids
}

func loadStoredEvent(t *testing.T, st *store.Store, eventID string) outbox.Event {
	t.Helper()
	var raw []byte
	if err := st.QueryRow(t.Context(),
		`SELECT envelope FROM domain_events_outbox WHERE event_id = $1`, eventID).Scan(&raw); err != nil {
		t.Fatalf("load stored event %s: %v", eventID, err)
	}
	var event outbox.Event
	if err := json.Unmarshal(raw, &event); err != nil {
		t.Fatalf("decode stored event %s: %v", eventID, err)
	}
	return event
}

func commitTaxpayerStatusChange(t *testing.T, st *store.Store, subject, action, previous, next string) string {
	t.Helper()
	writer := audit.NewWriter(clock.NewFixedClock(testInstant))
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return writer.WriteHistory(ctx, tx, audit.HistoryRecord{
			Target:               subject,
			TargetKind:           audit.TargetKindTaxpayer,
			TargetRevision:       1,
			Action:               action,
			Actor:                domain.PrincipalID("principal-checker-e1e"),
			Office:               "A",
			Outcome:              audit.OutcomeSuccess,
			PreviousState:        previous,
			NextState:            next,
			ChangedFields:        []string{"state"},
			Reason:               "status_decision",
			Purpose:              "taxpayer_status",
			BasisReference:       "basis-e1e-status",
			Channel:              audit.ChannelStaff,
			CorrelationReference: "req-e1e-status",
		})
	})
	if err != nil {
		t.Fatalf("commit taxpayer status change: %v", err)
	}
	var eventID string
	if err := st.QueryRow(t.Context(),
		`SELECT event_id FROM domain_events_outbox WHERE subject = $1 ORDER BY id DESC LIMIT 1`, subject).
		Scan(&eventID); err != nil {
		t.Fatalf("load committed taxpayer status event id: %v", err)
	}
	return eventID
}

func waitForHealthyAcknowledgements(t *testing.T, dispatcher *Dispatcher, eventIDs []string) {
	t.Helper()
	deadline := time.After(3 * time.Second)
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		allAcknowledged := true
		for _, eventID := range eventIDs {
			record, found, err := dispatcher.Delivery(t.Context(), "zzz-healthy", eventID)
			if err != nil {
				t.Fatalf("healthy delivery lookup: %v", err)
			}
			if !found || record.State != StateAcknowledged {
				allAcknowledged = false
				break
			}
		}
		if allAcknowledged {
			return
		}
		select {
		case <-deadline:
			t.Fatal("healthy destination was not acknowledged while failing destination was blocked")
		case <-ticker.C:
		}
	}
}

// Given 2 subscribers to 1 committed transition, when one is offline, then the
// other acknowledges immediately and the first receives the same event on
// recovery.
func TestE1eGivenTwoSubscribersWhenOneOfflineThenOtherAcknowledgesAndOfflineReceivesSameEventOnRecovery(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	c := newTestClock(testInstant)
	online := &delayRecorder{online: true}
	offline := &delayRecorder{}
	registry := NewRegistry()
	subscription := Subscription{Action: "taxpayer_dormant"}
	registerDestination(t, registry, Destination{
		ID: "online", Subscriptions: []Subscription{subscription},
		Grant: allowedGrant(), Sender: online,
	})
	registerDestination(t, registry, Destination{
		ID: "offline", Subscriptions: []Subscription{subscription},
		Grant: allowedGrant(), Sender: offline,
	})
	eventID := commitTaxpayerStatusChange(t, st, "taxpayer-e1e-two-subscribers",
		"taxpayer_dormant", "active", "dormant")
	stored := loadStoredEvent(t, st, eventID)

	cfg := testConfig()
	cfg.MaxAttempts = 3
	cfg.RetryBase = 30 * time.Second
	dispatcher := NewDispatcher(st, c, cfg, registry)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	result, err := dispatcher.DispatchDue(ctx)
	if err != nil {
		t.Fatalf("first DispatchDue: %v", err)
	}
	if result.Acknowledged != 1 || result.Failed != 1 {
		t.Fatalf("first DispatchDue result = %+v", result)
	}

	onlineRecord, found, err := dispatcher.Delivery(t.Context(), "online", eventID)
	if err != nil || !found || onlineRecord.State != StateAcknowledged || onlineRecord.Attempts != 1 {
		t.Fatalf("online delivery = %+v found=%v err=%v", onlineRecord, found, err)
	}
	onlineEvents := eventIDs(online.snapshot())
	if !reflect.DeepEqual(onlineEvents, []string{eventID}) {
		t.Fatalf("online events = %v, want [%s]", onlineEvents, eventID)
	}
	offlineRecord, found, err := dispatcher.Delivery(t.Context(), "offline", eventID)
	if err != nil || !found || offlineRecord.State != StatePending || offlineRecord.Attempts != 1 {
		t.Fatalf("offline delivery before recovery = %+v found=%v err=%v", offlineRecord, found, err)
	}
	if got := offline.snapshot(); len(got) != 0 {
		t.Fatalf("offline events before recovery = %d, want 0", len(got))
	}

	offline.setOnline(true)
	c.Advance(30 * time.Second)
	result, err = dispatcher.DispatchDue(ctx)
	if err != nil {
		t.Fatalf("recovery DispatchDue: %v", err)
	}
	if result.Acknowledged != 1 || result.Failed != 0 {
		t.Fatalf("recovery DispatchDue result = %+v", result)
	}
	offlineRecord, found, err = dispatcher.Delivery(t.Context(), "offline", eventID)
	if err != nil || !found || offlineRecord.State != StateAcknowledged || offlineRecord.Attempts != 2 {
		t.Fatalf("offline delivery after recovery = %+v found=%v err=%v", offlineRecord, found, err)
	}
	recovered := offline.snapshot()
	if len(recovered) != 1 || !reflect.DeepEqual(recovered[0], stored) {
		t.Fatalf("offline recovered event = %+v, want stored event %+v", recovered, stored)
	}
	if got := eventIDs(online.snapshot()); !reflect.DeepEqual(got, []string{eventID}) {
		t.Fatalf("online events after recovery = %v, want no duplicate [%s]", got, eventID)
	}
}

// Given 1 unsubscribed recipient, when a taxpayer status change commits, then
// it receives no payload or delivery record.
func TestE1eGivenUnsubscribedRecipientWhenTaxpayerStatusChangeCommitsThenNoPayloadOrDeliveryRecord(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	c := newTestClock(testInstant)
	subscribed := &delayRecorder{online: true}
	unsubscribed := &delayRecorder{online: true}
	registry := NewRegistry()
	registerDestination(t, registry, Destination{
		ID: "status-subscriber",
		Subscriptions: []Subscription{
			{EventType: outbox.EventType("taxpayer_dormant")},
		},
		Grant: allowedGrant(), Sender: subscribed,
	})
	registerDestination(t, registry, Destination{
		ID: "unsubscribed-recipient",
		Subscriptions: []Subscription{
			{EventType: outbox.EventType("application_approved")},
		},
		Grant: allowedGrant(), Sender: unsubscribed,
	})
	eventID := commitTaxpayerStatusChange(t, st, "taxpayer-e1e-unsubscribed",
		"taxpayer_dormant", "active", "dormant")
	dispatcher := NewDispatcher(st, c, testConfig(), registry)
	result, err := dispatcher.DispatchDue(t.Context())
	if err != nil {
		t.Fatalf("DispatchDue: %v", err)
	}
	if result.Acknowledged != 1 || result.Failed != 0 || result.DeadLettered != 0 {
		t.Fatalf("DispatchDue result = %+v", result)
	}
	if got := eventIDs(subscribed.snapshot()); !reflect.DeepEqual(got, []string{eventID}) {
		t.Fatalf("subscribed events = %v, want [%s]", got, eventID)
	}
	if got := unsubscribed.snapshot(); len(got) != 0 {
		t.Fatalf("unsubscribed recipient received %d payloads, want 0", len(got))
	}
	record, found, err := dispatcher.Delivery(t.Context(), "status-subscriber", eventID)
	if err != nil || !found || record.State != StateAcknowledged {
		t.Fatalf("subscribed delivery = %+v found=%v err=%v", record, found, err)
	}
	for label, query := range map[string]string{
		"delivery rows": `SELECT count(*) FROM event_delivery
			WHERE destination = 'unsubscribed-recipient' AND event_id = $1`,
		"attempt rows": `SELECT count(*) FROM event_delivery_attempt
			WHERE destination = 'unsubscribed-recipient' AND event_id = $1`,
		"dead letter rows": `SELECT count(*) FROM event_dead_letter
			WHERE destination = 'unsubscribed-recipient' AND event_id = $1`,
		"applied rows": `SELECT count(*) FROM receiver_applied_change
			WHERE receiver = 'unsubscribed-recipient' AND event_id = $1`,
	} {
		if got := scalarCount(t, st, query, eventID); got != 0 {
			t.Fatalf("unsubscribed %s = %d, want 0", label, got)
		}
	}
}

func TestE1eRegistrationValidationAndDuplicateIdentifierRejected(t *testing.T) {
	t.Parallel()
	registry := NewRegistry()
	invalid := []struct {
		name        string
		destination Destination
		want        string
	}{
		{name: "missing id", destination: Destination{}, want: "identifier is required"},
		{name: "blank id", destination: Destination{ID: "   "}, want: "identifier is required"},
		{name: "empty subscription", destination: Destination{
			ID: "empty-sub", Subscriptions: []Subscription{{}},
		}, want: "at least one event criterion"},
		{name: "blank pattern", destination: Destination{
			ID: "blank-pattern", Subscriptions: []Subscription{{Action: "   "}},
		}, want: "pattern is blank"},
		{name: "bad pattern", destination: Destination{
			ID: "bad-pattern", Subscriptions: []Subscription{{EventType: "["}},
		}, want: "invalid event type pattern"},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := registry.Register(tc.destination)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Register(%s) = %v, want containing %q", tc.name, err, tc.want)
			}
		})
	}
	registerDestination(t, registry, Destination{
		ID: "duplicate", Subscriptions: []Subscription{{EventType: "io.civiclevy.registry.*"}},
		Grant: allowedGrant(),
	})
	err := registry.Register(Destination{
		ID: "duplicate", Subscriptions: []Subscription{{Action: "anything"}},
		Grant: allowedGrant(),
	})
	if err == nil || !strings.Contains(err.Error(), "already registered") {
		t.Fatalf("duplicate Register = %v, want already registered error", err)
	}
	var nilRegistry *Registry
	if err := nilRegistry.Register(Destination{ID: "x"}); err == nil {
		t.Fatal("nil registry Register = nil, want error")
	}
	if nilRegistry.Names() != nil || nilRegistry.Subscribers(outbox.Event{}) != nil {
		t.Fatal("nil registry lookup returned destinations")
	}
	if _, found := nilRegistry.Destination("x"); found {
		t.Fatal("nil registry Destination found = true")
	}
	if nilRegistry.Subscribed("x", outbox.Event{}) {
		t.Fatal("nil registry Subscribed = true")
	}
}

func TestE1eRegistryLookupAndSubscriptionMatching(t *testing.T) {
	t.Parallel()
	registry := NewRegistry()
	registerDestination(t, registry, Destination{
		ID: "zeta", Subscriptions: []Subscription{{EventType: outbox.EventType("*")}},
		Grant: allowedGrant(),
	})
	registerDestination(t, registry, Destination{
		ID: "alpha", Subscriptions: []Subscription{
			{EventType: outbox.EventType("application_submitted")},
			{Action: "taxpayer_dormant", TargetKind: "taxpayer"},
		},
		Grant: allowedGrant(),
	})
	names := registry.Names()
	if !reflect.DeepEqual(names, []string{"alpha", "zeta"}) {
		t.Fatalf("Names() = %v, want [alpha zeta]", names)
	}
	destination, found := registry.Destination("alpha")
	if !found || destination.ID != "alpha" || len(destination.Subscriptions) != 2 {
		t.Fatalf("Destination(alpha) = %+v found=%v", destination, found)
	}
	if _, found := registry.Destination("missing"); found {
		t.Fatal("Destination(missing) found = true")
	}
	event := outbox.Event{
		Type: outbox.EventType("application_submitted"),
		Data: outbox.TransitionData{Action: "application_submitted", TargetKind: "registration-application"},
	}
	if got := registry.Subscribers(event); !reflect.DeepEqual(got, []string{"alpha", "zeta"}) {
		t.Fatalf("Subscribers(application_submitted) = %v", got)
	}
	if !registry.Subscribed("alpha", event) || !registry.Subscribed("zeta", event) {
		t.Fatal("expected event did not match subscribed destinations")
	}
	other := outbox.Event{
		Type: outbox.EventType("application_approved"),
		Data: outbox.TransitionData{Action: "application_approved", TargetKind: "registration-application"},
	}
	if got := registry.Subscribers(other); !reflect.DeepEqual(got, []string{"zeta"}) {
		t.Fatalf("Subscribers(application_approved) = %v, want [zeta]", got)
	}
	if registry.Subscribed("alpha", other) {
		t.Fatal("alpha subscribed to unrelated event")
	}
}

func TestE1eEmptySubscriptionSetReceivesNothing(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	c := newTestClock(testInstant)
	empty := &delayRecorder{online: true}
	subscribed := &delayRecorder{online: true}
	registry := NewRegistry()
	registerDestination(t, registry, Destination{
		ID: "empty-subscriptions", Grant: allowedGrant(), Sender: empty,
	})
	registerDestination(t, registry, Destination{
		ID:            "subscribed",
		Subscriptions: []Subscription{{Action: "application_submitted"}},
		Grant:         allowedGrant(),
		Sender:        subscribed,
	})
	event := commitEvent(t, st, transition("empty-subject", "application_submitted", "draft", "submitted"))
	dispatcher := NewDispatcher(st, c, testConfig(), registry)
	result, err := dispatcher.DispatchDue(t.Context())
	if err != nil {
		t.Fatalf("DispatchDue: %v", err)
	}
	if result.Acknowledged != 1 || result.Failed != 0 {
		t.Fatalf("DispatchDue result = %+v", result)
	}
	if got := empty.snapshot(); len(got) != 0 {
		t.Fatalf("empty subscription destination received %d events, want 0", len(got))
	}
	if got := eventIDs(subscribed.snapshot()); !reflect.DeepEqual(got, []string{event.ID}) {
		t.Fatalf("subscribed events = %v, want [%s]", got, event.ID)
	}
	for label, query := range map[string]string{
		"delivery rows": `SELECT count(*) FROM event_delivery
			WHERE destination = 'empty-subscriptions' AND event_id = $1`,
		"attempt rows": `SELECT count(*) FROM event_delivery_attempt
			WHERE destination = 'empty-subscriptions' AND event_id = $1`,
		"dead letter rows": `SELECT count(*) FROM event_dead_letter
			WHERE destination = 'empty-subscriptions' AND event_id = $1`,
	} {
		if got := scalarCount(t, st, query, event.ID); got != 0 {
			t.Fatalf("empty subscription %s = %d, want 0", label, got)
		}
	}
}

func TestE1eSubscriptionMatchingRoutesAAndNotBAndBoth(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	c := newTestClock(testInstant)
	onlyEventA := &delayRecorder{online: true}
	onlyKindB := &delayRecorder{online: true}
	onlyActionOther := &delayRecorder{online: true}
	both := &delayRecorder{online: true}
	registry := NewRegistry()
	subA := Subscription{EventType: outbox.EventType("application_submitted")}
	subB := Subscription{TargetKind: "taxpayer"}
	registerDestination(t, registry, Destination{
		ID: "only-a", Subscriptions: []Subscription{subA},
		Grant: allowedGrant(), Sender: onlyEventA,
	})
	registerDestination(t, registry, Destination{
		ID: "only-b", Subscriptions: []Subscription{subB},
		Grant: allowedGrant(), Sender: onlyKindB,
	})
	registerDestination(t, registry, Destination{
		ID: "only-other-action", Subscriptions: []Subscription{{Action: "application_approved"}},
		Grant: allowedGrant(), Sender: onlyActionOther,
	})
	registerDestination(t, registry, Destination{
		ID: "both", Subscriptions: []Subscription{subA, subB},
		Grant: allowedGrant(), Sender: both,
	})
	eventA := commitEvent(t, st, transition("matching-subject-a",
		"application_submitted", "draft", "submitted"))
	eventB := commitTaxpayerStatusChange(t, st, "matching-subject-b",
		"taxpayer_dormant", "active", "dormant")
	dispatcher := NewDispatcher(st, c, testConfig(), registry)
	result, err := dispatcher.DispatchDue(t.Context())
	if err != nil {
		t.Fatalf("DispatchDue: %v", err)
	}
	if result.Acknowledged != 4 || result.Failed != 0 {
		t.Fatalf("DispatchDue result = %+v", result)
	}
	if got := eventIDs(onlyEventA.snapshot()); !reflect.DeepEqual(got, []string{eventA.ID}) {
		t.Fatalf("only-a events = %v, want [%s]", got, eventA.ID)
	}
	if got := eventIDs(onlyKindB.snapshot()); !reflect.DeepEqual(got, []string{eventB}) {
		t.Fatalf("only-b events = %v, want [%s]", got, eventB)
	}
	if got := onlyActionOther.snapshot(); len(got) != 0 {
		t.Fatalf("only-other-action events = %d, want 0", len(got))
	}
	if got := eventIDs(both.snapshot()); !reflect.DeepEqual(got, []string{eventA.ID, eventB}) {
		t.Fatalf("both events = %v, want [%s %s]", got, eventA.ID, eventB)
	}
	if got := scalarCount(t, st,
		`SELECT count(*) FROM event_delivery WHERE destination = 'only-other-action'`); got != 0 {
		t.Fatalf("only-other-action delivery rows = %d, want 0", got)
	}
}

func TestE1eGrantFilteringProducesDifferentPerDestinationProjections(t *testing.T) {
	t.Parallel()
	event, first, second := runGrantFilteringDispatch(t)
	assertGrantProjections(t, event, first, second)
}

func runGrantFilteringDispatch(t *testing.T) (outbox.Event, outbox.Event, outbox.Event) {
	t.Helper()
	st := storetest.NewRegistry(t)
	c := newTestClock(testInstant)
	nextOnly := &delayRecorder{online: true}
	previousAndTarget := &delayRecorder{online: true}
	registry := NewRegistry()
	subscription := Subscription{Action: "taxpayer_dormant"}
	registerDestination(t, registry, Destination{
		ID: "next-only", Subscriptions: []Subscription{subscription},
		Grant:  auth.Principal{Fields: []string{"/next_state"}},
		Sender: nextOnly,
	})
	registerDestination(t, registry, Destination{
		ID: "previous-and-target", Subscriptions: []Subscription{subscription},
		Grant:  auth.Principal{Fields: []string{"/data/previous_state", "/data/target"}},
		Sender: previousAndTarget,
	})
	event := commitEvent(t, st, outbox.Transition{
		Subject:              "taxpayer-e1e-grant",
		TargetKind:           "taxpayer",
		Revision:             1,
		Action:               "taxpayer_dormant",
		PreviousState:        "active",
		NextState:            "dormant",
		ChangedFields:        []string{"state", "status"},
		Actor:                "principal-checker-grant",
		Office:               "A",
		Outcome:              "success",
		Reason:               "secret-reason-value",
		Purpose:              "taxpayer_status",
		BasisReference:       "basis-secret-value",
		Channel:              "staff",
		CorrelationReference: "req-grant",
		Time:                 testInstant,
	})
	dispatcher := NewDispatcher(st, c, testConfig(), registry)
	result, err := dispatcher.DispatchDue(t.Context())
	if err != nil {
		t.Fatalf("DispatchDue: %v", err)
	}
	if result.Acknowledged != 2 || result.Failed != 0 {
		t.Fatalf("DispatchDue result = %+v", result)
	}
	projectedNext := nextOnly.snapshot()
	projectedPrevious := previousAndTarget.snapshot()
	if len(projectedNext) != 1 || len(projectedPrevious) != 1 {
		t.Fatalf("projected event counts = %d/%d, want 1/1",
			len(projectedNext), len(projectedPrevious))
	}
	return event, projectedNext[0], projectedPrevious[0]
}

func assertGrantProjections(t *testing.T, event, first, second outbox.Event) {
	t.Helper()
	if first.ID != event.ID || first.Type != event.Type || first.Subject != event.Subject {
		t.Fatalf("next-only envelope metadata changed: %+v", first)
	}
	if first.Data.NextState != "dormant" {
		t.Fatalf("next-only next_state = %q, want dormant", first.Data.NextState)
	}
	if first.Data.Target != "" || first.Data.Action != "" || first.Data.PreviousState != "" ||
		first.Data.Actor != "" || first.Data.Office != "" || first.Data.Reason != "" ||
		first.Data.Purpose != "" || first.Data.BasisReference != "" ||
		first.Data.Channel != "" || first.Data.CorrelationReference != "" ||
		len(first.Data.ChangedFields) != 0 {
		t.Fatalf("next-only leaked fields outside grant: %+v", first.Data)
	}
	if second.Data.PreviousState != "active" || second.Data.Target != "taxpayer-e1e-grant" {
		t.Fatalf("previous-and-target projection = %+v", second.Data)
	}
	if second.Data.NextState != "" || second.Data.Action != "" || second.Data.Actor != "" ||
		second.Data.Reason != "" || second.Data.Revision != 0 ||
		len(second.Data.ChangedFields) != 0 {
		t.Fatalf("previous-and-target leaked fields outside grant: %+v", second.Data)
	}
	if reflect.DeepEqual(first.Data, second.Data) {
		t.Fatal("different grants produced identical payload projections")
	}
	for label, payload := range map[string]outbox.TransitionData{
		"next-only": first.Data, "previous-and-target": second.Data,
	} {
		encoded, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshal %s projection: %v", label, err)
		}
		if strings.Contains(string(encoded), "secret") ||
			strings.Contains(string(encoded), "principal-checker-grant") {
			t.Fatalf("%s projection leaked sensitive value: %s", label, encoded)
		}
	}
}

func TestE1eGrantPermittingNothingRecordsEventWithEmptyProjection(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	c := newTestClock(testInstant)
	nothing := &delayRecorder{online: true}
	registry := NewRegistry()
	registerDestination(t, registry, Destination{
		ID:            "no-grant",
		Subscriptions: []Subscription{{Action: "taxpayer_dormant"}},
		Grant:         auth.Principal{},
		Sender:        nothing,
	})
	event := commitEvent(t, st, outbox.Transition{
		Subject:       "taxpayer-e1e-no-grant",
		TargetKind:    "taxpayer",
		Revision:      1,
		Action:        "taxpayer_dormant",
		PreviousState: "active",
		NextState:     "dormant",
		ChangedFields: []string{"state"},
		Actor:         "principal-checker-nothing",
		Reason:        "secret-reason",
		Time:          testInstant,
	})
	dispatcher := NewDispatcher(st, c, testConfig(), registry)
	result, err := dispatcher.DispatchDue(t.Context())
	if err != nil {
		t.Fatalf("DispatchDue: %v", err)
	}
	if result.Acknowledged != 1 || result.Failed != 0 {
		t.Fatalf("DispatchDue result = %+v", result)
	}
	record, found, err := dispatcher.Delivery(t.Context(), "no-grant", event.ID)
	if err != nil || !found || record.State != StateAcknowledged || record.Attempts != 1 {
		t.Fatalf("no-grant delivery = %+v found=%v err=%v", record, found, err)
	}
	events := nothing.snapshot()
	if len(events) != 1 || events[0].ID != event.ID {
		t.Fatalf("no-grant events = %+v, want one event %s", events, event.ID)
	}
	if !reflect.DeepEqual(events[0].Data, outbox.TransitionData{}) {
		t.Fatalf("no-grant projection = %+v, want empty", events[0].Data)
	}
	encoded, err := json.Marshal(events[0].Data)
	if err != nil {
		t.Fatalf("marshal empty projection: %v", err)
	}
	if strings.Contains(string(encoded), "secret") ||
		strings.Contains(string(encoded), "taxpayer-e1e-no-grant") {
		t.Fatalf("no-grant projection leaked data: %s", encoded)
	}
}

func TestE1eGrantProjectionHandlesNestedAndArrayFields(t *testing.T) {
	t.Parallel()
	event := outbox.Event{
		ID: "evt-nested", Type: outbox.TaskEventType, Subject: "case:nested",
		Data: outbox.TransitionData{
			Target:             "case-nested",
			Action:             "task_routed",
			ChangedFields:      []string{"state", "task"},
			OutstandingPeriods: []string{"p1", "p2"},
			TaskPayload: &outbox.TaskPayload{
				CaseReference: "case-nested",
				Action:        "refund",
				Deadline:      testInstant,
			},
		},
	}
	filtered, err := filterEvent(auth.Principal{
		Fields: []string{"/task_payload/case_reference", "/changed_fields/1"},
	}, event)
	if err != nil {
		t.Fatalf("filterEvent: %v", err)
	}
	if filtered.ID != event.ID || filtered.Type != event.Type {
		t.Fatalf("envelope changed: %+v", filtered)
	}
	if filtered.Data.TaskPayload == nil || filtered.Data.TaskPayload.CaseReference != "case-nested" {
		t.Fatalf("nested projection = %+v", filtered.Data.TaskPayload)
	}
	if filtered.Data.TaskPayload.Action != "" || !filtered.Data.TaskPayload.Deadline.IsZero() {
		t.Fatalf("nested projection leaked payload fields: %+v", filtered.Data.TaskPayload)
	}
	if !reflect.DeepEqual(filtered.Data.ChangedFields, []string{"task"}) {
		t.Fatalf("filtered changed fields = %v, want [task]", filtered.Data.ChangedFields)
	}
	if filtered.Data.Target != "" || len(filtered.Data.OutstandingPeriods) != 0 {
		t.Fatalf("nested projection leaked fields: %+v", filtered.Data)
	}
}

type dispatchOutcome struct {
	result Result
	err    error
}

func TestE1eFailingDestinationDoesNotDelayOrReorderHealthyDestination(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	c := newTestClock(testInstant)
	healthy := &delayRecorder{online: true}
	failing := newBlockingFailingSender()
	defer failing.release()
	registry := failingDestinationRegistry(t, failing, healthy)
	first := commitEvent(t, st, transition("independent-subject", "application_submitted", "draft", "submitted"))
	second := commitEvent(t, st, transition("independent-subject", "application_approved", "submitted", "approved"))
	third := commitEvent(t, st, transition("independent-subject", "registration_completed", "approved", "completed"))
	committed := []string{first.ID, second.ID, third.ID}

	dispatcher := NewDispatcher(st, c, failingRetryConfig(), registry)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	outcomes := dispatchAsync(ctx, dispatcher)
	assertHealthyDispatch(t, dispatcher, healthy, committed)
	failing.release()
	outcome := awaitDispatch(t, outcomes)
	assertFailingDispatchOutcome(t, outcome)
	if calls := failing.callCount(); calls != 1 {
		t.Fatalf("failing sender calls = %d, want 1", calls)
	}
	assertFailingDeliveryRecords(t, dispatcher, first.ID, second.ID, third.ID)
	assertFailingRetry(ctx, t, dispatcher, c, healthy, committed, first.ID)
}

type blockingFailingSender struct {
	waitCh    chan struct{}
	releaseCh func()
	mu        sync.Mutex
	calls     int
	sender    SenderFunc
}

func newBlockingFailingSender() *blockingFailingSender {
	waitCh := make(chan struct{})
	return &blockingFailingSender{waitCh: waitCh, releaseCh: sync.OnceFunc(func() { close(waitCh) })}
}

func (b *blockingFailingSender) release() { b.releaseCh() }

func (b *blockingFailingSender) callCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.calls
}

func (b *blockingFailingSender) senderFunc() SenderFunc {
	b.sender = SenderFunc(func(ctx context.Context, _ string, _ outbox.Event) error {
		select {
		case <-b.waitCh:
		case <-ctx.Done():
			return ctx.Err()
		}
		b.mu.Lock()
		b.calls++
		b.mu.Unlock()
		return errors.New("destination failing")
	})
	return b.sender
}

func failingDestinationRegistry(t *testing.T, failing *blockingFailingSender, healthy *delayRecorder) *Registry {
	t.Helper()
	registry := NewRegistry()
	subscription := Subscription{TargetKind: "registration-application"}
	registerDestination(t, registry, Destination{
		ID: "aaa-failing", Subscriptions: []Subscription{subscription},
		Grant: allowedGrant(), Sender: failing.senderFunc(),
	})
	registerDestination(t, registry, Destination{
		ID: "zzz-healthy", Subscriptions: []Subscription{subscription},
		Grant: allowedGrant(), Sender: healthy,
	})
	return registry
}

func failingRetryConfig() Config {
	cfg := testConfig()
	cfg.MaxAttempts = 3
	cfg.RetryBase = 30 * time.Second
	return cfg
}

func dispatchAsync(ctx context.Context, dispatcher *Dispatcher) chan dispatchOutcome {
	outcomes := make(chan dispatchOutcome, 1)
	go func() {
		result, err := dispatcher.DispatchDue(ctx)
		outcomes <- dispatchOutcome{result: result, err: err}
	}()
	return outcomes
}

func awaitDispatch(t *testing.T, outcomes chan dispatchOutcome) dispatchOutcome {
	t.Helper()
	select {
	case outcome := <-outcomes:
		return outcome
	case <-time.After(3 * time.Second):
		t.Fatal("DispatchDue did not finish after releasing failing destination")
		return dispatchOutcome{}
	}
}

func assertHealthyDispatch(t *testing.T, dispatcher *Dispatcher, healthy *delayRecorder, committed []string) {
	t.Helper()
	waitForHealthyAcknowledgements(t, dispatcher, committed)
	gotHealthy := eventIDs(healthy.snapshot())
	if !reflect.DeepEqual(gotHealthy, committed) {
		t.Fatalf("healthy stream order = %v, want %v", gotHealthy, committed)
	}
	for _, eventID := range committed {
		record, found, err := dispatcher.Delivery(t.Context(), "zzz-healthy", eventID)
		if err != nil || !found || record.State != StateAcknowledged || record.Attempts != 1 {
			t.Fatalf("healthy delivery %s = %+v found=%v err=%v", eventID, record, found, err)
		}
	}
}

func assertFailingDispatchOutcome(t *testing.T, outcome dispatchOutcome) {
	t.Helper()
	if outcome.err != nil {
		t.Fatalf("DispatchDue: %v", outcome.err)
	}
	if outcome.result.Acknowledged != 3 || outcome.result.Failed != 1 {
		t.Fatalf("DispatchDue result = %+v", outcome.result)
	}
}

func assertFailingDeliveryRecords(t *testing.T, dispatcher *Dispatcher, firstID, secondID, thirdID string) {
	t.Helper()
	failingHead, found, err := dispatcher.Delivery(t.Context(), "aaa-failing", firstID)
	if err != nil || !found || failingHead.State != StatePending ||
		failingHead.Attempts != 1 || !strings.Contains(failingHead.LastError, "destination failing") {
		t.Fatalf("failing head delivery = %+v found=%v err=%v", failingHead, found, err)
	}
	for _, eventID := range []string{secondID, thirdID} {
		record, found, err := dispatcher.Delivery(t.Context(), "aaa-failing", eventID)
		if err != nil || !found || record.State != StatePending || record.Attempts != 0 {
			t.Fatalf("blocked failing delivery %s = %+v found=%v err=%v", eventID, record, found, err)
		}
	}
}

func assertFailingRetry(ctx context.Context, t *testing.T, dispatcher *Dispatcher, c *testClock, healthy *delayRecorder, committed []string, firstID string) {
	t.Helper()
	c.Advance(30 * time.Second)
	result, err := dispatcher.DispatchDue(ctx)
	if err != nil {
		t.Fatalf("retry DispatchDue: %v", err)
	}
	if result.Acknowledged != 0 || result.Failed != 1 {
		t.Fatalf("retry DispatchDue result = %+v", result)
	}
	if got := eventIDs(healthy.snapshot()); !reflect.DeepEqual(got, committed) {
		t.Fatalf("healthy stream after retry = %v, want %v", got, committed)
	}
	failingHead, found, err := dispatcher.Delivery(ctx, "aaa-failing", firstID)
	if err != nil || !found || failingHead.State != StatePending || failingHead.Attempts != 2 {
		t.Fatalf("failing head after retry = %+v found=%v err=%v", failingHead, found, err)
	}
}

func TestE1ePerDestinationOrderingAcrossOfflineRecovery(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	c := newTestClock(testInstant)
	ordered := &delayRecorder{}
	registry := NewRegistry()
	registerDestination(t, registry, Destination{
		ID:            "ordered-destination",
		Subscriptions: []Subscription{{TargetKind: "registration-application"}},
		Grant:         allowedGrant(),
		Sender:        ordered,
	})
	first, second, third := commitOrderingEvents(t, st)
	committed := []string{first.ID, second.ID, third.ID}
	dispatcher := NewDispatcher(st, c, failingRetryConfig(), registry)
	assertOfflineDispatchState(t, dispatcher, ordered, first.ID, second.ID, third.ID)
	assertOfflineRecoveredDispatch(t, dispatcher, c, ordered, committed)
	assertPostRecoveryIdle(t, dispatcher, ordered, committed)
}

func commitOrderingEvents(t *testing.T, st *store.Store) (outbox.Event, outbox.Event, outbox.Event) {
	t.Helper()
	first := commitEvent(t, st, transition("offline-order-subject", "application_submitted", "draft", "submitted"))
	second := commitEvent(t, st, transition("offline-order-subject", "application_approved", "submitted", "approved"))
	third := commitEvent(t, st, transition("offline-order-subject", "registration_completed", "approved", "completed"))
	return first, second, third
}

func assertOfflineDispatchState(t *testing.T, dispatcher *Dispatcher, ordered *delayRecorder, firstID, secondID, thirdID string) {
	t.Helper()
	result, err := dispatcher.DispatchDue(t.Context())
	if err != nil {
		t.Fatalf("offline DispatchDue: %v", err)
	}
	if result.Failed != 1 || result.Acknowledged != 0 {
		t.Fatalf("offline DispatchDue result = %+v", result)
	}
	if got := ordered.snapshot(); len(got) != 0 {
		t.Fatalf("offline destination received %d events, want 0", len(got))
	}
	head, found, err := dispatcher.Delivery(t.Context(), "ordered-destination", firstID)
	if err != nil || !found || head.State != StatePending || head.Attempts != 1 {
		t.Fatalf("offline head delivery = %+v found=%v err=%v", head, found, err)
	}
	for _, eventID := range []string{secondID, thirdID} {
		record, found, err := dispatcher.Delivery(t.Context(), "ordered-destination", eventID)
		if err != nil || !found || record.State != StatePending || record.Attempts != 0 {
			t.Fatalf("queued delivery %s = %+v found=%v err=%v", eventID, record, found, err)
		}
	}
}

func assertOfflineRecoveredDispatch(t *testing.T, dispatcher *Dispatcher, c *testClock, ordered *delayRecorder, committed []string) {
	t.Helper()
	ordered.setOnline(true)
	c.Advance(30 * time.Second)
	result, err := dispatcher.DispatchDue(t.Context())
	if err != nil {
		t.Fatalf("recovery DispatchDue: %v", err)
	}
	if result.Acknowledged != 3 || result.Failed != 0 {
		t.Fatalf("recovery DispatchDue result = %+v", result)
	}
	if got := eventIDs(ordered.snapshot()); !reflect.DeepEqual(got, committed) {
		t.Fatalf("recovered delivery order = %v, want %v", got, committed)
	}
	for i, eventID := range committed {
		record, found, err := dispatcher.Delivery(t.Context(), "ordered-destination", eventID)
		if err != nil || !found || record.State != StateAcknowledged {
			t.Fatalf("recovered delivery %s = %+v found=%v err=%v", eventID, record, found, err)
		}
		wantAttempts := 1
		if i == 0 {
			wantAttempts = 2
		}
		if record.Attempts != wantAttempts {
			t.Fatalf("recovered delivery %s attempts = %d, want %d",
				eventID, record.Attempts, wantAttempts)
		}
	}
}

func assertPostRecoveryIdle(t *testing.T, dispatcher *Dispatcher, ordered *delayRecorder, committed []string) {
	t.Helper()
	result, err := dispatcher.DispatchDue(t.Context())
	if err != nil || len(result.Deliveries) != 0 {
		t.Fatalf("post-recovery DispatchDue result=%+v err=%v", result, err)
	}
	if got := eventIDs(ordered.snapshot()); !reflect.DeepEqual(got, committed) {
		t.Fatalf("post-recovery order = %v, want %v", got, committed)
	}
}

func TestE1eSingleDeliveryPerSubscribedDestinationAndNoRedeliveryAfterRecovery(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	c := newTestClock(testInstant)
	firstDestination := &delayRecorder{online: true}
	secondDestination := &delayRecorder{online: true}
	registry := NewRegistry()
	subscription := Subscription{TargetKind: "registration-application"}
	registerDestination(t, registry, Destination{
		ID: "first-destination", Subscriptions: []Subscription{subscription},
		Grant: allowedGrant(), Sender: firstDestination,
	})
	registerDestination(t, registry, Destination{
		ID: "second-destination", Subscriptions: []Subscription{subscription},
		Grant: allowedGrant(), Sender: secondDestination,
	})
	dispatcher := NewDispatcher(st, c, failingRetryConfig(), registry)
	first, second := dispatchTwoEvents(t, st, dispatcher, firstDestination, secondDestination)
	assertDeliveryDedupState(t, st, first.ID, second.ID)
	assertDeliveryDedupAttempts(t, dispatcher, first.ID, second.ID)
}

func dispatchTwoEvents(t *testing.T, st *store.Store, dispatcher *Dispatcher, firstDestination, secondDestination *delayRecorder) (outbox.Event, outbox.Event) {
	t.Helper()
	c := dispatcher.clock.(*testClock)
	first := commitEvent(t, st, transition("dedupe-subject", "application_submitted", "draft", "submitted"))
	result, err := dispatcher.DispatchDue(t.Context())
	if err != nil || result.Acknowledged != 2 {
		t.Fatalf("first DispatchDue result=%+v err=%v", result, err)
	}
	secondDestination.setOnline(false)
	second := commitEvent(t, st, transition("dedupe-subject", "application_approved", "submitted", "approved"))
	result, err = dispatcher.DispatchDue(t.Context())
	if err != nil || result.Acknowledged != 1 || result.Failed != 1 {
		t.Fatalf("second DispatchDue result=%+v err=%v", result, err)
	}
	if got := eventIDs(firstDestination.snapshot()); !reflect.DeepEqual(got, []string{first.ID, second.ID}) {
		t.Fatalf("first destination events = %v, want [%s %s]", got, first.ID, second.ID)
	}
	if got := eventIDs(secondDestination.snapshot()); !reflect.DeepEqual(got, []string{first.ID}) {
		t.Fatalf("second destination events while offline = %v, want [%s]", got, first.ID)
	}
	secondDestination.setOnline(true)
	c.Advance(30 * time.Second)
	assertDeliveryRecovery(t, dispatcher, firstDestination, secondDestination, first.ID, second.ID)
	return first, second
}

func assertDeliveryRecovery(t *testing.T, dispatcher *Dispatcher, firstDestination, secondDestination *delayRecorder, firstID, secondID string) {
	t.Helper()
	result, err := dispatcher.DispatchDue(t.Context())
	if err != nil || result.Acknowledged != 1 || result.Failed != 0 {
		t.Fatalf("recovery DispatchDue result=%+v err=%v", result, err)
	}
	if got := eventIDs(firstDestination.snapshot()); !reflect.DeepEqual(got, []string{firstID, secondID}) {
		t.Fatalf("first destination after recovery = %v, want [%s %s]", got, firstID, secondID)
	}
	if got := eventIDs(secondDestination.snapshot()); !reflect.DeepEqual(got, []string{firstID, secondID}) {
		t.Fatalf("second destination after recovery = %v, want [%s %s]", got, firstID, secondID)
	}
}

func assertDeliveryDedupState(t *testing.T, st *store.Store, firstID, secondID string) {
	t.Helper()
	if got := scalarCount(t, st, `SELECT count(*) FROM event_delivery`); got != 4 {
		t.Fatalf("event_delivery rows = %d, want 4", got)
	}
	for _, destination := range []string{"first-destination", "second-destination"} {
		for _, eventID := range []string{firstID, secondID} {
			if got := scalarCount(t, st,
				`SELECT count(*) FROM event_delivery WHERE destination = $1 AND event_id = $2`,
				destination, eventID); got != 1 {
				t.Fatalf("delivery rows for %s/%s = %d, want 1", destination, eventID, got)
			}
		}
	}
}

func assertDeliveryDedupAttempts(t *testing.T, dispatcher *Dispatcher, firstID, secondID string) {
	t.Helper()
	firstAttempts, err := dispatcher.Attempts(t.Context(), "second-destination", firstID)
	if err != nil || len(firstAttempts) != 1 || firstAttempts[0].Outcome != OutcomeAcknowledged {
		t.Fatalf("second destination first event attempts = %+v err=%v", firstAttempts, err)
	}
	secondAttempts, err := dispatcher.Attempts(t.Context(), "second-destination", secondID)
	if err != nil || len(secondAttempts) != 2 ||
		secondAttempts[0].Outcome != OutcomeFailed ||
		secondAttempts[1].Outcome != OutcomeAcknowledged {
		t.Fatalf("second destination second event attempts = %+v err=%v", secondAttempts, err)
	}
}
