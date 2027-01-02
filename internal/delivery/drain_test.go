package delivery

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestCheckDrainedFollowsSubscriptionsAndLeases(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	c := newTestClock(testInstant)
	ctx := t.Context()
	event := commitEvent(t, st, transition("check-drain", "application_submitted", "draft", "submitted"))
	registry := testRegistry(t, map[string]Sender{"local": NewReceiverSender(NewLocalReceiver(st, c))})
	d := NewDispatcher(st, c, testConfig(), registry)
	check := func(state string) {
		t.Helper()
		err := d.CheckDrained(ctx)
		if err == nil || !strings.Contains(err.Error(), "registry: local event "+event.ID+": "+state) {
			t.Fatalf("expected %s for %s, got %v", state, event.ID, err)
		}
	}
	check("missing delivery")
	if err := d.materialize(ctx, c.Now()); err != nil {
		t.Fatal(err)
	}
	check(StatePending)
	claims, err := d.claimReady(ctx)
	if err != nil || len(claims) != 1 {
		t.Fatalf("claims = %d, %v", len(claims), err)
	}
	check(StateClaimed)
	c.Advance(testConfig().LeaseDuration)
	check(StateClaimed)
	if result, err := d.DispatchDue(ctx); err != nil || result.Acknowledged != 1 {
		t.Fatalf("recovery: %+v, %v", result, err)
	}
	if err := d.CheckDrained(ctx); err != nil {
		t.Fatal(err)
	}
	if err := registry.Register(Destination{ID: "new", Subscriptions: []Subscription{{EventType: event.Type}}}); err != nil {
		t.Fatal(err)
	}
	if err := d.CheckDrained(ctx); err == nil || !strings.Contains(err.Error(), "new event "+event.ID+": missing delivery") {
		t.Fatalf("new subscription: %v", err)
	}
}

func TestObservedPollRetainsSinkAndHookFailures(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	event := commitEvent(t, st, transition("observe", "application_submitted", "draft", "submitted"))
	failure := errors.New("sink down")
	hook := errors.New("hook down")
	// Outlast the window in which a poll waits for its source, as a loaded CI
	// runner does, so the first observed poll reports the source in flight.
	sender := SenderFunc(func(context.Context, string, outbox.Event) error {
		time.Sleep(250 * time.Millisecond)
		return failure
	})
	cfg := testConfig()
	cfg.MaxAttempts = 1
	d := NewDispatcher(st, newTestClock(testInstant), cfg, testRegistry(t, map[string]Sender{"local": sender}))
	d.RunObserved(ctx, func(result Result, err error) {
		// A slow first pass stays in flight and reports nothing yet. Wait for
		// the poll that collects its result.
		if len(result.InFlightSources) > 0 && result.DeadLettered == 0 {
			return
		}
		cancel()
		if !errors.Is(err, hook) || result.DeadLettered != 1 || result.Deliveries[0].Error != failure.Error() {
			t.Errorf("poll = %+v, %v", result, err)
		}
	}, func(context.Context) error { return hook })
	if _, err := st.Exec(t.Context(), `UPDATE event_delivery SET state='acknowledged', acknowledged_at=$1, dead_lettered_at=NULL WHERE event_id=$2`, testInstant, event.ID); err != nil {
		t.Fatal(err)
	}
	if err := d.CheckDrained(t.Context()); err == nil || !strings.Contains(err.Error(), "unresolved letter") || !strings.Contains(err.Error(), failure.Error()) {
		t.Fatalf("unresolved letter: %v", err)
	}
}
