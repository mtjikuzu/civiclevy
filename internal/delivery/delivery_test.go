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
	st := storetest.New(t)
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
	dispatcher = NewDispatcher(st, c, testConfig(), map[string]Sender{"local": sender})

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
	st := storetest.New(t)
	c := newTestClock(testInstant)
	event := commitEvent(t, st, transition("lost-ack-subject", "application_submitted", "draft", "submitted"))

	cfg := testConfig()
	cfg.RetryBase = time.Minute
	var mu sync.Mutex
	acks := 0
	attempts := 0
	receiver1 := NewLocalReceiver(st, c)
	sender1 := SenderFunc(func(ctx context.Context, destination string, ev outbox.Event) error {
		mu.Lock()
		attempts++
		mu.Unlock()
		if err := receiver1.Receive(ctx, destination, ev); err != nil {
			return err
		}
		mu.Lock()
		acks++
		mu.Unlock()
		return errors.New("acknowledgement lost")
	})
	dispatcher1 := NewDispatcher(st, c, cfg, map[string]Sender{"local": sender1})
	result, err := dispatcher1.DispatchDue(t.Context())
	if err != nil {
		t.Fatalf("first DispatchDue: %v", err)
	}
	if result.Failed != 1 || result.Acknowledged != 0 {
		t.Fatalf("first dispatch result = %+v", result)
	}

	// Restart with a fresh dispatcher and receiver after the retry deadline.
	c.Set(testInstant.Add(2 * time.Minute))
	receiver2 := NewLocalReceiver(st, c)
	sender2 := SenderFunc(func(ctx context.Context, destination string, ev outbox.Event) error {
		mu.Lock()
		attempts++
		mu.Unlock()
		if err := receiver2.Receive(ctx, destination, ev); err != nil {
			return err
		}
		mu.Lock()
		acks++
		mu.Unlock()
		return nil
	})
	dispatcher2 := NewDispatcher(st, c, cfg, map[string]Sender{"local": sender2})
	result, err = dispatcher2.DispatchDue(t.Context())
	if err != nil {
		t.Fatalf("second DispatchDue: %v", err)
	}
	if result.Acknowledged != 1 || result.Failed != 0 {
		t.Fatalf("second dispatch result = %+v", result)
	}

	mu.Lock()
	ackCount, attemptCount := acks, attempts
	mu.Unlock()
	if attemptCount != 2 {
		t.Fatalf("attempts = %d, want 2", attemptCount)
	}
	if ackCount != 2 {
		t.Fatalf("receiver acknowledgements observed = %d, want 2", ackCount)
	}
	if got := scalarCount(t, st,
		`SELECT count(*) FROM receiver_applied_change WHERE receiver = 'local' AND event_id = $1`,
		event.ID); got != 1 {
		t.Fatalf("apply count = %d, want 1", got)
	}
	if got := scalarCount(t, st,
		`SELECT count(*) FROM delivery_receiver_dedup WHERE receiver = 'local' AND event_id = $1`,
		event.ID); got != 1 {
		t.Fatalf("dedup record count = %d, want 1", got)
	}
	record, found, err := dispatcher2.Delivery(t.Context(), "local", event.ID)
	if err != nil || !found {
		t.Fatalf("delivery lookup = %+v found=%v err=%v", record, found, err)
	}
	if record.State != StateAcknowledged || record.Attempts != 2 || record.AcknowledgedAt == nil {
		t.Fatalf("delivery after duplicate ack = %+v", record)
	}
	history, err := dispatcher2.Attempts(t.Context(), "local", event.ID)
	if err != nil || len(history) != 2 {
		t.Fatalf("attempt history = %+v err=%v", history, err)
	}
	if history[0].Outcome != OutcomeFailed || history[1].Outcome != OutcomeAcknowledged {
		t.Fatalf("attempt outcomes = %+v", history)
	}
}

func TestAttemptLimitAndHeadOfLineBlocking(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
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
	dispatcher := NewDispatcher(st, c, cfg, map[string]Sender{"local": sender})

	result, err := dispatcher.DispatchDue(t.Context())
	if err != nil || result.Failed != 1 {
		t.Fatalf("attempt 1 result=%+v err=%v", result, err)
	}
	record, found, err := dispatcher.Delivery(t.Context(), "local", first.ID)
	if err != nil || !found || record.State != StatePending || record.Attempts != 1 {
		t.Fatalf("attempt 1 delivery = %+v found=%v err=%v", record, found, err)
	}
	if record.NextAttemptAt == nil || !record.NextAttemptAt.Equal(testInstant.Add(time.Minute)) {
		t.Fatalf("attempt 1 next deadline = %v", record.NextAttemptAt)
	}
	secondRecord, found, err := dispatcher.Delivery(t.Context(), "local", second.ID)
	if err != nil || !found || secondRecord.State != StatePending || secondRecord.Attempts != 0 {
		t.Fatalf("second delivery after attempt 1 = %+v found=%v err=%v", secondRecord, found, err)
	}

	c.Set(testInstant.Add(time.Minute))
	result, err = dispatcher.DispatchDue(t.Context())
	if err != nil || result.Failed != 1 {
		t.Fatalf("attempt 2 result=%+v err=%v", result, err)
	}
	c.Set(testInstant.Add(3 * time.Minute))
	result, err = dispatcher.DispatchDue(t.Context())
	if err != nil || result.DeadLettered != 1 {
		t.Fatalf("attempt 3 result=%+v err=%v", result, err)
	}

	if got := recorder.ids(); len(got) != 3 {
		t.Fatalf("sender attempts = %d, want 3 (%v)", len(got), got)
	}
	for _, id := range recorder.ids() {
		if id != first.ID {
			t.Fatalf("later event %s was dispatched while first was unresolved", id)
		}
	}
	deadRecord, found, err := dispatcher.Delivery(t.Context(), "local", first.ID)
	if err != nil || !found {
		t.Fatalf("dead-lettered delivery lookup = %+v found=%v err=%v", deadRecord, found, err)
	}
	if deadRecord.State != StateDeadLettered || deadRecord.Attempts != 3 ||
		deadRecord.DeadLetteredAt == nil || deadRecord.LastError == "" {
		t.Fatalf("dead-lettered delivery = %+v", deadRecord)
	}
	secondRecord, found, err = dispatcher.Delivery(t.Context(), "local", second.ID)
	if err != nil || !found || secondRecord.State != StatePending || secondRecord.Attempts != 0 {
		t.Fatalf("blocked later delivery = %+v found=%v err=%v", secondRecord, found, err)
	}
	letters, err := dispatcher.ListDeadLetters(t.Context(), "local")
	if err != nil || len(letters) != 1 {
		t.Fatalf("dead letters = %+v err=%v", letters, err)
	}
	if letters[0].EventID != first.ID || letters[0].Subject != "blocked-subject" ||
		letters[0].Attempts != 3 || letters[0].RecoveredAt != nil {
		t.Fatalf("dead letter = %+v", letters[0])
	}
	lookup, found, err := dispatcher.LookupDeadLetter(t.Context(), "local", first.ID)
	if err != nil || !found || lookup.ID != letters[0].ID {
		t.Fatalf("dead letter lookup = %+v found=%v err=%v", lookup, found, err)
	}
}

func TestRetryDeadlineSuppressesDispatchUntilDeadlineThenRetryFires(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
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
		if attempt == 1 {
			return errors.New("temporary outage")
		}
		return nil
	})
	dispatcher := NewDispatcher(st, c, cfg, map[string]Sender{"local": sender})

	result, err := dispatcher.DispatchDue(t.Context())
	if err != nil || result.Failed != 1 {
		t.Fatalf("first dispatch result=%+v err=%v", result, err)
	}
	record, found, err := dispatcher.Delivery(t.Context(), "local", event.ID)
	if err != nil || !found || record.State != StatePending || record.Attempts != 1 {
		t.Fatalf("after failure delivery = %+v found=%v err=%v", record, found, err)
	}
	deadline := testInstant.Add(30 * time.Second)
	if record.NextAttemptAt == nil || !record.NextAttemptAt.Equal(deadline) {
		t.Fatalf("retry deadline = %v, want %v", record.NextAttemptAt, deadline)
	}

	c.Set(deadline.Add(-time.Second))
	result, err = dispatcher.DispatchDue(t.Context())
	if err != nil {
		t.Fatalf("before deadline DispatchDue: %v", err)
	}
	if result.Acknowledged != 0 || result.Failed != 0 {
		t.Fatalf("before deadline result = %+v", result)
	}
	mu.Lock()
	beforeCalls := calls
	mu.Unlock()
	if beforeCalls != 1 {
		t.Fatalf("sender calls before deadline = %d, want 1", beforeCalls)
	}
	record, _, _ = dispatcher.Delivery(t.Context(), "local", event.ID)
	if record.State != StatePending || record.NextAttemptAt == nil || !record.NextAttemptAt.Equal(deadline) {
		t.Fatalf("before deadline delivery = %+v", record)
	}

	c.Set(deadline)
	result, err = dispatcher.DispatchDue(t.Context())
	if err != nil || result.Acknowledged != 1 {
		t.Fatalf("at deadline result=%+v err=%v", result, err)
	}
	mu.Lock()
	afterCalls := calls
	mu.Unlock()
	if afterCalls != 2 {
		t.Fatalf("sender calls at deadline = %d, want 2", afterCalls)
	}
	record, found, err = dispatcher.Delivery(t.Context(), "local", event.ID)
	if err != nil || !found || record.State != StateAcknowledged || record.Attempts != 2 {
		t.Fatalf("after retry delivery = %+v found=%v err=%v", record, found, err)
	}
}

func TestLeaseExpiryAfterCrashAbandonCausesReclaimAndRedeliveryInOrder(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	c := newTestClock(testInstant)
	first := commitEvent(t, st, transition("lease-subject", "application_submitted", "draft", "submitted"))
	second := commitEvent(t, st, transition("lease-subject", "application_approved", "submitted", "approved"))

	cfg := testConfig()
	cfg.LeaseDuration = 10 * time.Second
	cfg.MaxAttempts = 5
	crashed := NewDispatcher(st, c, cfg, map[string]Sender{"local": SenderFunc(
		func(context.Context, string, outbox.Event) error { return nil })})
	if err := crashed.materialize(t.Context(), testInstant); err != nil {
		t.Fatalf("materialize: %v", err)
	}
	claimed, err := crashed.claimReady(t.Context())
	if err != nil {
		t.Fatalf("claimReady: %v", err)
	}
	if len(claimed) != 1 || claimed[0].eventID != first.ID {
		t.Fatalf("initial claim = %+v, want only %s", claimed, first.ID)
	}
	// The delivering process crashes after claiming without recording a result.
	secondRecord, found, err := crashed.Delivery(t.Context(), "local", second.ID)
	if err != nil || !found || secondRecord.State != StatePending || secondRecord.Attempts != 0 {
		t.Fatalf("blocked delivery = %+v found=%v err=%v", secondRecord, found, err)
	}

	c.Set(testInstant.Add(5 * time.Second))
	stillClaimed, err := crashed.claimReady(t.Context())
	if err != nil || len(stillClaimed) != 0 {
		t.Fatalf("claim before lease expiry = %+v err=%v", stillClaimed, err)
	}

	c.Set(testInstant.Add(10 * time.Second))
	receiver := NewLocalReceiver(st, c)
	recorder := &eventRecorder{}
	restarted := NewDispatcher(st, c, cfg, map[string]Sender{"local": SenderFunc(
		func(ctx context.Context, destination string, event outbox.Event) error {
			if err := receiver.Receive(ctx, destination, event); err != nil {
				return err
			}
			recorder.add(event)
			return nil
		})})
	result, err := restarted.DispatchDue(t.Context())
	if err != nil || result.Acknowledged != 2 {
		t.Fatalf("restarted dispatch result=%+v err=%v", result, err)
	}
	gotOrder := recorder.ids()
	if len(gotOrder) != 2 || gotOrder[0] != first.ID || gotOrder[1] != second.ID {
		t.Fatalf("redelivery order = %v, want [%s %s]", gotOrder, first.ID, second.ID)
	}
	firstRecord, found, err := restarted.Delivery(t.Context(), "local", first.ID)
	if err != nil || !found || firstRecord.State != StateAcknowledged || firstRecord.Attempts != 2 {
		t.Fatalf("reclaimed delivery = %+v found=%v err=%v", firstRecord, found, err)
	}
	history, err := restarted.Attempts(t.Context(), "local", first.ID)
	if err != nil || len(history) != 2 {
		t.Fatalf("attempts = %+v err=%v", history, err)
	}
	if history[0].Outcome != OutcomeAbandoned || history[1].Outcome != OutcomeAcknowledged {
		t.Fatalf("attempt outcomes = %+v", history)
	}
	applied := appliedEventIDs(t, st)
	if len(applied) != 2 || applied[0] != first.ID || applied[1] != second.ID {
		t.Fatalf("applied order = %v", applied)
	}
}

func TestRecoveryRequeueDeadLetteredEventLetsOrderKeyDrainInOrder(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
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
		if shouldFail {
			return errors.New("still unavailable")
		}
		recorder.add(event)
		return nil
	})
	dispatcher := NewDispatcher(st, c, cfg, map[string]Sender{"local": sender})
	result, err := dispatcher.DispatchDue(t.Context())
	if err != nil || result.DeadLettered != 1 {
		t.Fatalf("dead-letter dispatch result=%+v err=%v", result, err)
	}
	result, err = dispatcher.DispatchDue(t.Context())
	if err != nil || len(result.Deliveries) != 0 {
		t.Fatalf("blocked dispatch result=%+v err=%v", result, err)
	}

	mu.Lock()
	fail = false
	mu.Unlock()
	requeued, err := dispatcher.RequeueDeadLetter(t.Context(), "local", first.ID)
	if err != nil || !requeued {
		t.Fatalf("RequeueDeadLetter = %v err=%v", requeued, err)
	}
	requeued, err = dispatcher.RequeueDeadLetter(t.Context(), "local", first.ID)
	if err != nil || requeued {
		t.Fatalf("second RequeueDeadLetter = %v err=%v", requeued, err)
	}
	lookup, found, err := dispatcher.LookupDeadLetter(t.Context(), "local", first.ID)
	if err != nil || !found || lookup.RecoveredAt == nil || lookup.RecoveryAction != "requeued" {
		t.Fatalf("resolved dead letter = %+v found=%v err=%v", lookup, found, err)
	}
	letters, err := dispatcher.ListDeadLetters(t.Context(), "local")
	if err != nil || len(letters) != 0 {
		t.Fatalf("unresolved dead letters = %+v err=%v", letters, err)
	}
	record, found, err := dispatcher.Delivery(t.Context(), "local", first.ID)
	if err != nil || !found || record.State != StatePending || record.Attempts != 1 {
		t.Fatalf("requeued delivery = %+v found=%v err=%v", record, found, err)
	}

	result, err = dispatcher.DispatchDue(t.Context())
	if err != nil || result.Acknowledged != 2 {
		t.Fatalf("drain dispatch result=%+v err=%v", result, err)
	}
	gotOrder := recorder.ids()
	if len(gotOrder) != 2 || gotOrder[0] != first.ID || gotOrder[1] != second.ID {
		t.Fatalf("drained order = %v, want [%s %s]", gotOrder, first.ID, second.ID)
	}
	for _, id := range []string{first.ID, second.ID} {
		deliveryRecord, found, err := dispatcher.Delivery(t.Context(), "local", id)
		if err != nil || !found || deliveryRecord.State != StateAcknowledged {
			t.Fatalf("delivery %s = %+v found=%v err=%v", id, deliveryRecord, found, err)
		}
	}
}

func TestIndependenceAcrossSubjectsAndDestinations(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	c := newTestClock(testInstant)
	a1 := commitEvent(t, st, transition("subject-a", "application_submitted", "draft", "submitted"))
	a2 := commitEvent(t, st, transition("subject-a", "application_approved", "submitted", "approved"))
	b1 := commitEvent(t, st, transition("subject-b", "application_submitted", "draft", "submitted"))

	cfg := testConfig()
	cfg.MaxAttempts = 1
	alphaRecorder := &eventRecorder{}
	betaRecorder := &eventRecorder{}
	alphaSender := SenderFunc(func(_ context.Context, _ string, event outbox.Event) error {
		if strings.HasPrefix(event.Subject, "subject-a") {
			return errors.New("alpha subject-a unavailable")
		}
		alphaRecorder.add(event)
		return nil
	})
	betaSender := SenderFunc(func(_ context.Context, _ string, event outbox.Event) error {
		betaRecorder.add(event)
		return nil
	})
	dispatcher := NewDispatcher(st, c, cfg, map[string]Sender{
		"alpha": alphaSender,
		"beta":  betaSender,
	})
	result, err := dispatcher.DispatchDue(t.Context())
	if err != nil {
		t.Fatalf("DispatchDue: %v", err)
	}
	if result.DeadLettered != 1 || result.Acknowledged != 4 {
		t.Fatalf("dispatch result = %+v", result)
	}
	if got := alphaRecorder.ids(); len(got) != 1 || got[0] != b1.ID {
		t.Fatalf("alpha sender events = %v, want [%s]", got, b1.ID)
	}
	betaOrder := betaRecorder.ids()
	if len(betaOrder) != 3 {
		t.Fatalf("beta sender events = %v, want 3 events", betaOrder)
	}
	var betaSubjectA []string
	for _, id := range betaOrder {
		if id == b1.ID {
			continue
		}
		betaSubjectA = append(betaSubjectA, id)
	}
	if len(betaSubjectA) != 2 || betaSubjectA[0] != a1.ID || betaSubjectA[1] != a2.ID {
		t.Fatalf("beta subject-a order = %v, want [%s %s]", betaSubjectA, a1.ID, a2.ID)
	}
	alphaA1, found, err := dispatcher.Delivery(t.Context(), "alpha", a1.ID)
	if err != nil || !found || alphaA1.State != StateDeadLettered {
		t.Fatalf("alpha a1 = %+v found=%v err=%v", alphaA1, found, err)
	}
	alphaA2, found, err := dispatcher.Delivery(t.Context(), "alpha", a2.ID)
	if err != nil || !found || alphaA2.State != StatePending || alphaA2.Attempts != 0 {
		t.Fatalf("alpha a2 = %+v found=%v err=%v", alphaA2, found, err)
	}
	alphaB1, found, err := dispatcher.Delivery(t.Context(), "alpha", b1.ID)
	if err != nil || !found || alphaB1.State != StateAcknowledged {
		t.Fatalf("alpha b1 = %+v found=%v err=%v", alphaB1, found, err)
	}
	betaA1, _, _ := dispatcher.Delivery(t.Context(), "beta", a1.ID)
	betaA2, _, _ := dispatcher.Delivery(t.Context(), "beta", a2.ID)
	if betaA1.State != StateAcknowledged || betaA2.State != StateAcknowledged {
		t.Fatalf("beta deliveries = %+v / %+v", betaA1, betaA2)
	}
}

func TestConcurrentDispatchersDoNotClaimTwiceOrBreakOrdering(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	c := newTestClock(testInstant)
	type subjectEvents struct {
		subject string
		ids     []string
	}
	subjects := make([]subjectEvents, 0, 4)
	for i := range 4 {
		subject := "concurrent-subject-" + string(rune('a'+i))
		first := commitEvent(t, st, transition(subject, "application_submitted", "draft", "submitted"))
		second := commitEvent(t, st, transition(subject, "application_approved", "submitted", "approved"))
		third := commitEvent(t, st, transition(subject, "registration_completed", "approved", "completed"))
		subjects = append(subjects, subjectEvents{
			subject: subject,
			ids:     []string{first.ID, second.ID, third.ID},
		})
	}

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
	dispatcher := NewDispatcher(st, c, cfg, map[string]Sender{"local": sender})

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
		if err != nil {
			t.Fatalf("concurrent DispatchDue error: %v", err)
		}
	}

	mu.Lock()
	got := append([]outbox.Event(nil), sent...)
	mu.Unlock()
	if len(got) != len(subjects)*3 {
		t.Fatalf("sent events = %d, want %d", len(got), len(subjects)*3)
	}
	seen := make(map[string]int, len(got))
	bySubject := make(map[string][]string, len(subjects))
	for _, event := range got {
		seen[event.ID]++
		if seen[event.ID] > 1 {
			t.Fatalf("event %s dispatched more than once", event.ID)
		}
		bySubject[event.Subject] = append(bySubject[event.Subject], event.ID)
	}
	for _, subject := range subjects {
		order := bySubject[subject.subject]
		if len(order) != 3 {
			t.Fatalf("subject %s dispatched %d events, want 3", subject.subject, len(order))
		}
		for i := range subject.ids {
			if order[i] != subject.ids[i] {
				t.Fatalf("subject %s order = %v, want %v", subject.subject, order, subject.ids)
			}
		}
	}
	deliveries, err := dispatcher.ListDeliveries(t.Context(), "local")
	if err != nil || len(deliveries) != len(subjects)*3 {
		t.Fatalf("deliveries = %d err=%v", len(deliveries), err)
	}
	for _, record := range deliveries {
		if record.State != StateAcknowledged || record.Attempts != 1 {
			t.Fatalf("delivery after concurrent dispatch = %+v", record)
		}
	}
}

func TestDuplicateDeliveryOfAppliedEventReturnsAckWithoutReapplicationAfterRestart(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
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
	dispatcher := NewDispatcher(st, c, testConfig(), map[string]Sender{
		"local": NewReceiverSender(restartedReceiver),
	})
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
