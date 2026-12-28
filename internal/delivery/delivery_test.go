package delivery

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

var testInstant = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func newTestClock(at time.Time) *testClock {
	return &testClock{now: at}
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Set(at time.Time) {
	c.mu.Lock()
	c.now = at
	c.mu.Unlock()
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func transition(subject, action, previous, next string) outbox.Transition {
	return outbox.Transition{
		Subject:       subject,
		TargetKind:    "registration-application",
		Revision:      1,
		Action:        action,
		PreviousState: previous,
		NextState:     next,
		ChangedFields: []string{"state"},
		Time:          testInstant,
	}
}

func commitEvent(t *testing.T, st *store.Store, tr outbox.Transition) outbox.Event {
	t.Helper()
	var event outbox.Event
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var appendErr error
		event, appendErr = outbox.AppendTransition(ctx, tx, tr)
		return appendErr
	})
	if err != nil {
		t.Fatalf("commit outbox event: %v", err)
	}
	return event
}

func testConfig() Config {
	return Config{
		MaxAttempts:   3,
		RetryBase:     30 * time.Second,
		RetryMax:      10 * time.Minute,
		LeaseDuration: 10 * time.Second,
		PollInterval:  5 * time.Millisecond,
	}
}

type eventRecorder struct {
	mu     sync.Mutex
	events []outbox.Event
}

func (r *eventRecorder) add(event outbox.Event) {
	r.mu.Lock()
	r.events = append(r.events, event)
	r.mu.Unlock()
}

func (r *eventRecorder) ids() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.events))
	for _, event := range r.events {
		out = append(out, event.ID)
	}
	return out
}

func appliedEventIDs(t *testing.T, st *store.Store) []string {
	t.Helper()
	rows, err := st.Query(t.Context(),
		`SELECT event_id FROM receiver_applied_change
		 WHERE receiver = 'local' ORDER BY id`)
	if err != nil {
		t.Fatalf("query applied changes: %v", err)
	}
	defer rows.Close()
	out := make([]string, 0)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan applied change: %v", err)
		}
		out = append(out, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate applied changes: %v", err)
	}
	return out
}

func scalarCount(t *testing.T, st *store.Store, query string, args ...any) int {
	t.Helper()
	var n int
	if err := st.QueryRow(t.Context(), query, args...).Scan(&n); err != nil {
		t.Fatalf("scalar count: %v", err)
	}
	return n
}

func TestOrderRestoredAfterOutageAndRestart(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	c := newTestClock(testInstant)
	first := commitEvent(t, st, transition("order-subject", "application_submitted", "draft", "submitted"))
	second := commitEvent(t, st, transition("order-subject", "application_approved", "submitted", "approved"))

	// Delivery is unavailable while both committed changes queue in the outbox.
	receiver := NewLocalReceiver(st, c)
	recorder := &eventRecorder{}
	var mu sync.Mutex
	var secondSawFirstAcknowledged bool
	var dispatcher *Dispatcher
	sender := SenderFunc(func(ctx context.Context, destination string, event outbox.Event) error {
		if err := receiver.Receive(ctx, destination, event); err != nil {
			return err
		}
		if event.ID == second.ID {
			record, found, err := dispatcher.Delivery(ctx, destination, first.ID)
			mu.Lock()
			secondSawFirstAcknowledged = err == nil && found && record.State == StateAcknowledged
			mu.Unlock()
		}
		recorder.add(event)
		return nil
	})
	// A fresh dispatcher after the restart resumes delivery from durable rows.
	dispatcher = NewDispatcher(st, c, testConfig(), testRegistry(t, map[string]Sender{"local": sender}))

	result, err := dispatcher.DispatchDue(t.Context())
	if err != nil {
		t.Fatalf("DispatchDue: %v", err)
	}
	if result.Acknowledged != 2 || result.Failed != 0 || result.DeadLettered != 0 {
		t.Fatalf("dispatch result = %+v", result)
	}
	gotOrder := recorder.ids()
	if len(gotOrder) != 2 || gotOrder[0] != first.ID || gotOrder[1] != second.ID {
		t.Fatalf("dispatched order = %v, want [%s %s]", gotOrder, first.ID, second.ID)
	}
	mu.Lock()
	sawFirst := secondSawFirstAcknowledged
	mu.Unlock()
	if !sawFirst {
		t.Fatal("second event was dispatched before the first was acknowledged")
	}
	applied := appliedEventIDs(t, st)
	if len(applied) != 2 || applied[0] != first.ID || applied[1] != second.ID {
		t.Fatalf("applied order = %v, want [%s %s]", applied, first.ID, second.ID)
	}
	firstRecord, found, err := dispatcher.Delivery(t.Context(), "local", first.ID)
	if err != nil || !found || firstRecord.State != StateAcknowledged {
		t.Fatalf("first delivery = %+v found=%v err=%v", firstRecord, found, err)
	}
	secondRecord, found, err := dispatcher.Delivery(t.Context(), "local", second.ID)
	if err != nil || !found || secondRecord.State != StateAcknowledged {
		t.Fatalf("second delivery = %+v found=%v err=%v", secondRecord, found, err)
	}
}

func TestLostAcknowledgementDuplicateAppliedOnce(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	c := newTestClock(testInstant)
	event := commitEvent(t, st, transition("lost-ack-subject", "application_submitted", "draft", "submitted"))
	cfg := testConfig()
	cfg.RetryBase = time.Minute
	var mu sync.Mutex
	acks, attempts := 0, 0
	receiver1 := NewLocalReceiver(st, c)
	sender1 := SenderFunc(func(ctx context.Context, destination string, ev outbox.Event) error {
		mu.Lock()
		attempts++
		mu.Unlock()
		requireNoError(t, "receive during lost ack", receiver1.Receive(ctx, destination, ev))
		mu.Lock()
		acks++
		mu.Unlock()
		return errors.New("acknowledgement lost")
	})
	dispatcher1 := NewDispatcher(st, c, cfg, testRegistry(t, map[string]Sender{"local": sender1}))
	result, err := dispatcher1.DispatchDue(t.Context())
	requireNoError(t, "first DispatchDue", err)
	requireEqual(t, "first failed", result.Failed, 1)
	requireEqual(t, "first acknowledged", result.Acknowledged, 0)

	// Restart with a fresh dispatcher and receiver after the retry deadline.
	c.Set(testInstant.Add(2 * time.Minute))
	receiver2 := NewLocalReceiver(st, c)
	sender2 := SenderFunc(func(ctx context.Context, destination string, ev outbox.Event) error {
		mu.Lock()
		attempts++
		mu.Unlock()
		requireNoError(t, "receive during retry", receiver2.Receive(ctx, destination, ev))
		mu.Lock()
		acks++
		mu.Unlock()
		return nil
	})
	dispatcher2 := NewDispatcher(st, c, cfg, testRegistry(t, map[string]Sender{"local": sender2}))
	result, err = dispatcher2.DispatchDue(t.Context())
	requireNoError(t, "second DispatchDue", err)
	requireEqual(t, "second acknowledged", result.Acknowledged, 1)
	requireEqual(t, "second failed", result.Failed, 0)

	mu.Lock()
	ackCount, attemptCount := acks, attempts
	mu.Unlock()
	requireEqual(t, "attempts", attemptCount, 2)
	requireEqual(t, "receiver acknowledgements", ackCount, 2)
	requireEqual(t, "apply count", scalarCount(t, st,
		`SELECT count(*) FROM receiver_applied_change WHERE receiver = 'local' AND event_id = $1`,
		event.ID), 1)
	requireEqual(t, "dedup record count", scalarCount(t, st,
		`SELECT count(*) FROM delivery_receiver_dedup WHERE receiver = 'local' AND event_id = $1`,
		event.ID), 1)
	record, found, err := dispatcher2.Delivery(t.Context(), "local", event.ID)
	requireNoError(t, "delivery lookup", err)
	requireTrue(t, "delivery found", found)
	requireEqual(t, "delivery state", record.State, StateAcknowledged)
	requireEqual(t, "delivery attempts", record.Attempts, 2)
	requireTrue(t, "delivery acknowledged at", record.AcknowledgedAt != nil)
	history, err := dispatcher2.Attempts(t.Context(), "local", event.ID)
	requireNoError(t, "attempt history", err)
	requireEqual(t, "attempt history length", len(history), 2)
	requireEqual(t, "first attempt outcome", history[0].Outcome, OutcomeFailed)
	requireEqual(t, "second attempt outcome", history[1].Outcome, OutcomeAcknowledged)
}

func TestAttemptLimitAndHeadOfLineBlocking(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	c := newTestClock(testInstant)
	first := commitEvent(t, st, transition("blocked-subject", "application_submitted", "draft", "submitted"))
	second := commitEvent(t, st, transition("blocked-subject", "application_approved", "submitted", "approved"))
	cfg := testConfig()
	cfg.MaxAttempts = 3
	cfg.RetryBase = time.Minute
	recorder := &eventRecorder{}
	sender := SenderFunc(func(_ context.Context, _ string, event outbox.Event) error {
		recorder.add(event)
		return errors.New("destination unavailable")
	})
	dispatcher := NewDispatcher(st, c, cfg, testRegistry(t, map[string]Sender{"local": sender}))

	result, err := dispatcher.DispatchDue(t.Context())
	requireNoError(t, "attempt 1", err)
	requireEqual(t, "attempt 1 failed", result.Failed, 1)
	assertAttemptDelivery(t, dispatcher, first.ID, 1)
	record, found, err := dispatcher.Delivery(t.Context(), "local", first.ID)
	requireNoError(t, "attempt 1 lookup", err)
	requireTrue(t, "attempt 1 found", found)
	requireTrue(t, "attempt 1 deadline", record.NextAttemptAt != nil && record.NextAttemptAt.Equal(testInstant.Add(time.Minute)))
	assertAttemptDelivery(t, dispatcher, second.ID, 0)

	c.Set(testInstant.Add(time.Minute))
	result, err = dispatcher.DispatchDue(t.Context())
	requireNoError(t, "attempt 2", err)
	requireEqual(t, "attempt 2 failed", result.Failed, 1)
	c.Set(testInstant.Add(3 * time.Minute))
	result, err = dispatcher.DispatchDue(t.Context())
	requireNoError(t, "attempt 3", err)
	requireEqual(t, "attempt 3 dead lettered", result.DeadLettered, 1)
	assertHeadOfLineBlocked(t, dispatcher, recorder, first.ID, second.ID)
}

func assertAttemptDelivery(t *testing.T, dispatcher *Dispatcher, eventID string, attempts int) {
	t.Helper()
	record, found, err := dispatcher.Delivery(t.Context(), "local", eventID)
	requireNoError(t, "delivery lookup", err)
	requireTrue(t, "delivery found", found)
	requireEqual(t, "delivery state", record.State, StatePending)
	requireEqual(t, "delivery attempts", record.Attempts, attempts)
}

func assertHeadOfLineBlocked(t *testing.T, dispatcher *Dispatcher, recorder *eventRecorder, firstID, secondID string) {
	t.Helper()
	ids := recorder.ids()
	requireEqual(t, "sender attempts", len(ids), 3)
	for _, id := range ids {
		requireEqual(t, "blocked dispatch id", id, firstID)
	}
	deadRecord, found, err := dispatcher.Delivery(t.Context(), "local", firstID)
	requireNoError(t, "dead-lettered lookup", err)
	requireTrue(t, "dead-lettered found", found)
	requireEqual(t, "dead-lettered state", deadRecord.State, StateDeadLettered)
	requireEqual(t, "dead-lettered attempts", deadRecord.Attempts, 3)
	requireTrue(t, "dead-lettered metadata", deadRecord.DeadLetteredAt != nil && deadRecord.LastError != "")
	assertAttemptDelivery(t, dispatcher, secondID, 0)
	letters, err := dispatcher.ListDeadLetters(t.Context(), "local")
	requireNoError(t, "list dead letters", err)
	requireEqual(t, "dead letters", len(letters), 1)
	requireEqual(t, "dead letter event", letters[0].EventID, firstID)
	requireEqual(t, "dead letter subject", letters[0].Subject, "blocked-subject")
	requireEqual(t, "dead letter attempts", letters[0].Attempts, 3)
	requireTrue(t, "unrecovered dead letter", letters[0].RecoveredAt == nil)
	lookup, found, err := dispatcher.LookupDeadLetter(t.Context(), "local", firstID)
	requireNoError(t, "dead letter lookup", err)
	requireTrue(t, "dead letter lookup found", found)
	requireEqual(t, "dead letter lookup id", lookup.ID, letters[0].ID)
}

func TestRetryDeadlineSuppressesDispatchUntilDeadlineThenRetryFires(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	c := newTestClock(testInstant)
	event := commitEvent(t, st, transition("retry-deadline-subject", "application_submitted", "draft", "submitted"))
	cfg := testConfig()
	cfg.RetryBase = 30 * time.Second
	var mu sync.Mutex
	calls := 0
	sender := SenderFunc(func(_ context.Context, _ string, _ outbox.Event) error {
		mu.Lock()
		calls++
		attempt := calls
		mu.Unlock()
		return failFirstAttempt(attempt)
	})
	dispatcher := NewDispatcher(st, c, cfg, testRegistry(t, map[string]Sender{"local": sender}))
	deadline := testInstant.Add(30 * time.Second)

	result, err := dispatcher.DispatchDue(t.Context())
	requireNoError(t, "first dispatch", err)
	requireEqual(t, "first dispatch failed", result.Failed, 1)
	assertRetryPending(t, dispatcher, event.ID, deadline, 1)
	c.Set(deadline.Add(-time.Second))
	result, err = dispatcher.DispatchDue(t.Context())
	requireNoError(t, "before deadline dispatch", err)
	requireEqual(t, "before deadline acknowledged", result.Acknowledged, 0)
	requireEqual(t, "before deadline failed", result.Failed, 0)
	assertSenderCalls(t, &mu, &calls, 1, "before deadline")
	assertRetryPending(t, dispatcher, event.ID, deadline, 1)

	c.Set(deadline)
	result, err = dispatcher.DispatchDue(t.Context())
	requireNoError(t, "at deadline dispatch", err)
	requireEqual(t, "at deadline acknowledged", result.Acknowledged, 1)
	assertSenderCalls(t, &mu, &calls, 2, "at deadline")
	record, found, err := dispatcher.Delivery(t.Context(), "local", event.ID)
	requireNoError(t, "after retry delivery", err)
	requireTrue(t, "after retry found", found)
	requireEqual(t, "after retry state", record.State, StateAcknowledged)
	requireEqual(t, "after retry attempts", record.Attempts, 2)
}

func failFirstAttempt(attempt int) error {
	if attempt == 1 {
		return errors.New("temporary outage")
	}
	return nil
}

func assertSenderCalls(t *testing.T, mu *sync.Mutex, calls *int, want int, label string) {
	t.Helper()
	mu.Lock()
	got := *calls
	mu.Unlock()
	requireEqual(t, "sender calls "+label, got, want)
}

func assertRetryPending(t *testing.T, dispatcher *Dispatcher, eventID string, deadline time.Time, attempts int) {
	t.Helper()
	record, found, err := dispatcher.Delivery(t.Context(), "local", eventID)
	requireNoError(t, "retry delivery", err)
	requireTrue(t, "retry delivery found", found)
	requireEqual(t, "retry pending state", record.State, StatePending)
	requireEqual(t, "retry pending attempts", record.Attempts, attempts)
	requireTrue(t, "retry pending deadline", record.NextAttemptAt != nil && record.NextAttemptAt.Equal(deadline))
}

func TestLeaseExpiryAfterCrashAbandonCausesReclaimAndRedeliveryInOrder(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	c := newTestClock(testInstant)
	first := commitEvent(t, st, transition("lease-subject", "application_submitted", "draft", "submitted"))
	second := commitEvent(t, st, transition("lease-subject", "application_approved", "submitted", "approved"))
	cfg := testConfig()
	cfg.LeaseDuration = 10 * time.Second
	cfg.MaxAttempts = 5
	crashed := NewDispatcher(st, c, cfg, testRegistry(t, map[string]Sender{"local": SenderFunc(
		func(context.Context, string, outbox.Event) error { return nil })}))
	requireNoError(t, "materialize", crashed.materialize(t.Context(), testInstant))
	claimed, err := crashed.claimReady(t.Context())
	requireNoError(t, "claimReady", err)
	requireEqual(t, "initial claim count", len(claimed), 1)
	requireEqual(t, "initial claim event", claimed[0].eventID, first.ID)
	// The delivering process crashes after claiming without recording a result.
	assertAttemptDelivery(t, crashed, second.ID, 0)
	c.Set(testInstant.Add(5 * time.Second))
	stillClaimed, err := crashed.claimReady(t.Context())
	requireNoError(t, "claim before expiry", err)
	requireEqual(t, "claims before expiry", len(stillClaimed), 0)

	c.Set(testInstant.Add(10 * time.Second))
	recorder := &eventRecorder{}
	receiver := NewLocalReceiver(st, c)
	restarted := NewDispatcher(st, c, cfg, testRegistry(t, map[string]Sender{"local": SenderFunc(
		func(ctx context.Context, destination string, event outbox.Event) error {
			requireNoError(t, "restarted receive", receiver.Receive(ctx, destination, event))
			recorder.add(event)
			return nil
		})}))
	result, err := restarted.DispatchDue(t.Context())
	requireNoError(t, "restarted dispatch", err)
	requireEqual(t, "restarted acknowledged", result.Acknowledged, 2)
	assertOrderedIDs(t, "redelivery order", recorder.ids(), first.ID, second.ID)
	assertAcknowledged(t, restarted, first.ID, 2)
	assertAttemptOutcomes(t, restarted, first.ID, OutcomeAbandoned, OutcomeAcknowledged)
	assertOrderedIDs(t, "applied order", appliedEventIDs(t, st), first.ID, second.ID)
}

func assertOrderedIDs(t *testing.T, label string, got []string, want ...string) {
	t.Helper()
	requireEqual(t, label+" length", len(got), len(want))
	for i := range want {
		requireEqual(t, label+" item", got[i], want[i])
	}
}

func assertAcknowledged(t *testing.T, dispatcher *Dispatcher, eventID string, attempts int) {
	t.Helper()
	record, found, err := dispatcher.Delivery(t.Context(), "local", eventID)
	requireNoError(t, "delivery lookup", err)
	requireTrue(t, "delivery found", found)
	requireEqual(t, "delivery state", record.State, StateAcknowledged)
	requireEqual(t, "delivery attempts", record.Attempts, attempts)
}

func assertAttemptOutcomes(t *testing.T, dispatcher *Dispatcher, eventID, first, second string) {
	t.Helper()
	history, err := dispatcher.Attempts(t.Context(), "local", eventID)
	requireNoError(t, "attempts", err)
	requireEqual(t, "attempt count", len(history), 2)
	requireEqual(t, "first outcome", history[0].Outcome, first)
	requireEqual(t, "second outcome", history[1].Outcome, second)
}

func TestRecoveryRequeueDeadLetteredEventLetsOrderKeyDrainInOrder(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	c := newTestClock(testInstant)
	first := commitEvent(t, st, transition("requeue-subject", "application_submitted", "draft", "submitted"))
	second := commitEvent(t, st, transition("requeue-subject", "application_approved", "submitted", "approved"))
	cfg := testConfig()
	cfg.MaxAttempts = 1
	var mu sync.Mutex
	fail := true
	recorder := &eventRecorder{}
	sender := SenderFunc(func(_ context.Context, _ string, event outbox.Event) error {
		mu.Lock()
		shouldFail := fail
		mu.Unlock()
		return sendUnlessFailing(event, shouldFail, recorder)
	})
	dispatcher := NewDispatcher(st, c, cfg, testRegistry(t, map[string]Sender{"local": sender}))
	result, err := dispatcher.DispatchDue(t.Context())
	requireNoError(t, "dead-letter dispatch", err)
	requireEqual(t, "dead-lettered count", result.DeadLettered, 1)
	result, err = dispatcher.DispatchDue(t.Context())
	requireNoError(t, "blocked dispatch", err)
	requireEqual(t, "blocked deliveries", len(result.Deliveries), 0)
	mu.Lock()
	fail = false
	mu.Unlock()
	assertRequeueResolution(t, dispatcher, first.ID)
	result, err = dispatcher.DispatchDue(t.Context())
	requireNoError(t, "drain dispatch", err)
	requireEqual(t, "drained acknowledged", result.Acknowledged, 2)
	assertOrderedIDs(t, "drained order", recorder.ids(), first.ID, second.ID)
	assertAcknowledgedState(t, dispatcher, first.ID)
	assertAcknowledgedState(t, dispatcher, second.ID)
}

func assertAcknowledgedState(t *testing.T, dispatcher *Dispatcher, eventID string) {
	t.Helper()
	record, found, err := dispatcher.Delivery(t.Context(), "local", eventID)
	requireNoError(t, "delivery lookup", err)
	requireTrue(t, "delivery found", found)
	requireEqual(t, "delivery state", record.State, StateAcknowledged)
}

func sendUnlessFailing(event outbox.Event, shouldFail bool, recorder *eventRecorder) error {
	if shouldFail {
		return errors.New("still unavailable")
	}
	recorder.add(event)
	return nil
}

func assertRequeueResolution(t *testing.T, dispatcher *Dispatcher, eventID string) {
	t.Helper()
	requeued, err := dispatcher.RequeueDeadLetter(t.Context(), "local", eventID)
	requireNoError(t, "RequeueDeadLetter", err)
	requireTrue(t, "RequeueDeadLetter requeued", requeued)
	requeued, err = dispatcher.RequeueDeadLetter(t.Context(), "local", eventID)
	requireNoError(t, "second RequeueDeadLetter", err)
	requireTrue(t, "second RequeueDeadLetter already requeued", !requeued)
	lookup, found, err := dispatcher.LookupDeadLetter(t.Context(), "local", eventID)
	requireNoError(t, "resolved dead letter lookup", err)
	requireTrue(t, "resolved dead letter found", found)
	requireTrue(t, "resolved dead letter recovery", lookup.RecoveredAt != nil && lookup.RecoveryAction == "requeued")
	letters, err := dispatcher.ListDeadLetters(t.Context(), "local")
	requireNoError(t, "unresolved dead letters", err)
	requireEqual(t, "unresolved dead letter count", len(letters), 0)
	assertAttemptDelivery(t, dispatcher, eventID, 1)
}

func TestIndependenceAcrossSubjectsAndDestinations(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	c := newTestClock(testInstant)
	a1 := commitEvent(t, st, transition("subject-a", "application_submitted", "draft", "submitted"))
	a2 := commitEvent(t, st, transition("subject-a", "application_approved", "submitted", "approved"))
	b1 := commitEvent(t, st, transition("subject-b", "application_submitted", "draft", "submitted"))
	cfg := testConfig()
	cfg.MaxAttempts = 1
	alphaRecorder := &eventRecorder{}
	betaRecorder := &eventRecorder{}
	alphaSender := SenderFunc(func(_ context.Context, _ string, event outbox.Event) error {
		return sendSubjectA(event, alphaRecorder)
	})
	betaSender := SenderFunc(func(_ context.Context, _ string, event outbox.Event) error {
		betaRecorder.add(event)
		return nil
	})
	dispatcher := NewDispatcher(st, c, cfg, testRegistry(t, map[string]Sender{"alpha": alphaSender, "beta": betaSender}))
	result, err := dispatcher.DispatchDue(t.Context())
	requireNoError(t, "DispatchDue", err)
	requireEqual(t, "dead lettered", result.DeadLettered, 1)
	requireEqual(t, "acknowledged", result.Acknowledged, 4)
	assertOrderedIDs(t, "alpha sender events", alphaRecorder.ids(), b1.ID)
	betaSubjectA := filterEventIDs(betaRecorder.ids(), b1.ID)
	assertOrderedIDs(t, "beta subject-a order", betaSubjectA, a1.ID, a2.ID)
	assertDeliveryState(t, dispatcher, "alpha", a1.ID, StateDeadLettered, 1)
	assertDeliveryState(t, dispatcher, "alpha", a2.ID, StatePending, 0)
	assertDeliveryState(t, dispatcher, "alpha", b1.ID, StateAcknowledged, -1)
	assertDeliveryState(t, dispatcher, "beta", a1.ID, StateAcknowledged, -1)
	assertDeliveryState(t, dispatcher, "beta", a2.ID, StateAcknowledged, -1)
}

func sendSubjectA(event outbox.Event, recorder *eventRecorder) error {
	if strings.HasPrefix(event.Subject, "subject-a") {
		return errors.New("alpha subject-a unavailable")
	}
	recorder.add(event)
	return nil
}

func filterEventIDs(ids []string, exclude string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if id != exclude {
			out = append(out, id)
		}
	}
	return out
}

func assertDeliveryState(t *testing.T, dispatcher *Dispatcher, destination, eventID, state string, attempts int) {
	t.Helper()
	record, found, err := dispatcher.Delivery(t.Context(), destination, eventID)
	requireNoError(t, "delivery lookup", err)
	requireTrue(t, "delivery found", found)
	requireEqual(t, "delivery state", record.State, state)
	if attempts >= 0 {
		requireEqual(t, "delivery attempts", record.Attempts, attempts)
	}
}

type deliverySubjectEvents struct {
	subject string
	ids     []string
}

func TestConcurrentDispatchersDoNotClaimTwiceOrBreakOrdering(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	c := newTestClock(testInstant)
	subjects := commitConcurrentSubjects(t, st)
	cfg := testConfig()
	cfg.MaxAttempts = 3
	var mu sync.Mutex
	var sent []outbox.Event
	sender := SenderFunc(func(_ context.Context, _ string, event outbox.Event) error {
		time.Sleep(time.Millisecond)
		mu.Lock()
		sent = append(sent, event)
		mu.Unlock()
		return nil
	})
	dispatcher := NewDispatcher(st, c, cfg, testRegistry(t, map[string]Sender{"local": sender}))
	runConcurrentDispatch(t, dispatcher)
	mu.Lock()
	got := append([]outbox.Event(nil), sent...)
	mu.Unlock()
	assertConcurrentSent(t, got, subjects)
	assertAllAcknowledged(t, dispatcher, len(subjects)*3)
}

func commitConcurrentSubjects(t *testing.T, st *store.Store) []deliverySubjectEvents {
	t.Helper()
	subjects := make([]deliverySubjectEvents, 0, 4)
	for i := range 4 {
		subject := "concurrent-subject-" + string(rune('a'+i))
		first := commitEvent(t, st, transition(subject, "application_submitted", "draft", "submitted"))
		second := commitEvent(t, st, transition(subject, "application_approved", "submitted", "approved"))
		third := commitEvent(t, st, transition(subject, "registration_completed", "approved", "completed"))
		subjects = append(subjects, deliverySubjectEvents{
			subject: subject,
			ids:     []string{first.ID, second.ID, third.ID},
		})
	}
	return subjects
}

func runConcurrentDispatch(t *testing.T, dispatcher *Dispatcher) {
	t.Helper()
	const workers = 3
	start := make(chan struct{})
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := dispatcher.DispatchDue(t.Context())
			errs <- err
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		requireNoError(t, "concurrent DispatchDue", err)
	}
}

func assertConcurrentSent(t *testing.T, got []outbox.Event, subjects []deliverySubjectEvents) {
	t.Helper()
	requireEqual(t, "sent events", len(got), len(subjects)*3)
	seen := make(map[string]int, len(got))
	bySubject := make(map[string][]string, len(subjects))
	for _, event := range got {
		seen[event.ID]++
		requireTrue(t, "event dispatched more than once", seen[event.ID] <= 1)
		bySubject[event.Subject] = append(bySubject[event.Subject], event.ID)
	}
	for _, subject := range subjects {
		assertOrderedIDs(t, "subject "+subject.subject, bySubject[subject.subject], subject.ids...)
	}
}

func assertAllAcknowledged(t *testing.T, dispatcher *Dispatcher, want int) {
	t.Helper()
	deliveries, err := dispatcher.ListDeliveries(t.Context(), "local")
	requireNoError(t, "list deliveries", err)
	requireEqual(t, "delivery count", len(deliveries), want)
	for _, record := range deliveries {
		requireEqual(t, "delivery state", record.State, StateAcknowledged)
		requireEqual(t, "delivery attempts", record.Attempts, 1)
	}
}

func TestDuplicateDeliveryOfAppliedEventReturnsAckWithoutReapplicationAfterRestart(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	c := newTestClock(testInstant)
	event := commitEvent(t, st, transition("duplicate-subject", "application_submitted", "draft", "submitted"))

	receiver := NewLocalReceiver(st, c)
	if err := receiver.Receive(t.Context(), "local", event); err != nil {
		t.Fatalf("first receive: %v", err)
	}
	if got := len(appliedEventIDs(t, st)); got != 1 {
		t.Fatalf("applied after first receive = %d, want 1", got)
	}
	if err := receiver.Receive(t.Context(), "local", event); err != nil {
		t.Fatalf("duplicate receive: %v", err)
	}
	if got := len(appliedEventIDs(t, st)); got != 1 {
		t.Fatalf("applied after duplicate receive = %d, want 1", got)
	}

	// A fresh dispatcher and receiver instance delivers the already-applied id.
	restartedReceiver := NewLocalReceiver(st, c)
	dispatcher := NewDispatcher(st, c, testConfig(), testRegistry(t, map[string]Sender{
		"local": NewReceiverSender(restartedReceiver),
	}))
	result, err := dispatcher.DispatchDue(t.Context())
	if err != nil || result.Acknowledged != 1 || result.Failed != 0 {
		t.Fatalf("restarted dispatch result=%+v err=%v", result, err)
	}
	if got := len(appliedEventIDs(t, st)); got != 1 {
		t.Fatalf("applied after duplicate dispatch = %d, want 1", got)
	}
	if err := restartedReceiver.Receive(t.Context(), "local", event); err != nil {
		t.Fatalf("fresh receiver duplicate: %v", err)
	}
	if got := scalarCount(t, st,
		`SELECT count(*) FROM delivery_receiver_dedup WHERE receiver = 'local' AND event_id = $1`,
		event.ID); got != 1 {
		t.Fatalf("dedup records = %d, want 1", got)
	}
	record, found, err := dispatcher.Delivery(t.Context(), "local", event.ID)
	if err != nil || !found || record.State != StateAcknowledged {
		t.Fatalf("delivery = %+v found=%v err=%v", record, found, err)
	}
}
