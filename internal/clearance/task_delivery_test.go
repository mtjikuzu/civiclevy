package clearance

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func requireErrorContains(t *testing.T, label string, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("%s = %v, want containing %q", label, err, want)
	}
}

func taskDeliveryConfig() delivery.Config {
	return delivery.Config{
		MaxAttempts:   3,
		RetryBase:     30 * time.Second,
		RetryMax:      10 * time.Minute,
		LeaseDuration: 10 * time.Second,
		PollInterval:  5 * time.Millisecond,
	}
}

func taskOutboxEvents(t *testing.T, db store.DBTX) []outbox.Event {
	t.Helper()
	return outboxEventsOfType(t, db, outbox.TaskEventType)
}

func makeTaskEvent(destination, idempotencyKey, orderingKey string) outbox.Event {
	deadline := testInstant.Add(48 * time.Hour)
	return outbox.Event{
		SpecVersion: outbox.SpecVersion,
		ID:          outbox.TaskEventID(idempotencyKey),
		Source:      outbox.Source,
		Type:        outbox.TaskEventType,
		Subject:     orderingKey,
		Time:        testInstant,
		Sequence:    1,
		Data: outbox.TransitionData{
			SchemaVersion:  outbox.TaskEventSchemaVersion,
			TaskID:         1,
			Destination:    destination,
			IdempotencyKey: idempotencyKey,
			OrderingKey:    orderingKey,
			TaskPayload: &outbox.TaskPayload{
				CaseReference: "case-router",
				Action:        ActionRefund,
				Deadline:      deadline,
			},
		},
	}
}

type recordingReceiver struct {
	mu     sync.Mutex
	events []outbox.Event
}

func (r *recordingReceiver) Receive(_ context.Context, _ string, event outbox.Event) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, event)
	return nil
}

func (r *recordingReceiver) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.events)
}

func (r *recordingReceiver) reset() {
	r.mu.Lock()
	r.events = nil
	r.mu.Unlock()
}

type scriptedReceiver struct {
	mu          sync.Mutex
	inner       delivery.Receiver
	failCalls   int
	loseAckCall int
	calls       int
	eventIDs    []string
	keys        []string
	onEvent     func(event outbox.Event)
}

func (r *scriptedReceiver) setFailCalls(n int) {
	r.mu.Lock()
	r.failCalls = n
	r.mu.Unlock()
}

func (r *scriptedReceiver) Receive(ctx context.Context, destination string, event outbox.Event) error {
	r.mu.Lock()
	r.calls++
	call := r.calls
	failCalls := r.failCalls
	loseAckCall := r.loseAckCall
	r.eventIDs = append(r.eventIDs, event.ID)
	if task, err := outbox.ReadTaskEvent(event); err == nil {
		r.keys = append(r.keys, task.IdempotencyKey)
	}
	r.mu.Unlock()
	if r.onEvent != nil {
		r.onEvent(event)
	}
	if call <= failCalls {
		return errors.New("destination temporarily unavailable")
	}
	if err := r.inner.Receive(ctx, destination, event); err != nil {
		return err
	}
	if call == loseAckCall {
		return errors.New("acknowledgement lost")
	}
	return nil
}

func (r *scriptedReceiver) snapshot() (calls int, eventIDs, keys []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls, append([]string(nil), r.eventIDs...), append([]string(nil), r.keys...)
}

func newConsumerMap(t *testing.T, st *store.Store, c clock.Clock,
	override func(destination string, inner delivery.Receiver) delivery.Receiver) map[string]delivery.Receiver {
	t.Helper()
	consumers := make(map[string]delivery.Receiver, len(outbox.TaskDestinationNames()))
	for _, destination := range outbox.TaskDestinationNames() {
		consumer, err := NewTaskConsumer(st, c, destination)
		requireNoError(t, "NewTaskConsumer "+destination, err)
		var receiver delivery.Receiver = consumer
		if override != nil {
			receiver = override(destination, consumer)
		}
		consumers[destination] = receiver
	}
	return consumers
}

func newTaskDispatcher(st *store.Store, c clock.Clock, cfg delivery.Config, router *TaskRouter) *delivery.Dispatcher {
	registry := delivery.NewRegistry()
	grant := auth.Principal{Fields: []string{"*"}}
	for _, destination := range outbox.TaskDestinationNames() {
		err := registry.Register(delivery.Destination{
			ID: destination,
			Subscriptions: []delivery.Subscription{{
				EventType: outbox.TaskEventType, Destination: destination,
			}},
			Grant:  grant,
			Sender: router,
		})
		if err != nil {
			panic(err)
		}
	}
	return delivery.NewDispatcher(st, c, cfg, registry)
}

func installInsertFailureTrigger(t *testing.T, st *store.Store, table, trigger, function string) {
	t.Helper()
	_, err := st.Exec(t.Context(),
		`CREATE FUNCTION `+function+`() RETURNS trigger LANGUAGE plpgsql AS $$
		 BEGIN RAISE EXCEPTION 'forced failure'; END; $$`)
	requireNoError(t, "create insert failure function", err)
	_, err = st.Exec(t.Context(),
		`CREATE TRIGGER `+trigger+` BEFORE INSERT ON `+table+
			` FOR EACH ROW EXECUTE FUNCTION `+function+`()`)
	requireNoError(t, "create insert failure trigger", err)
}

func appliedCount(t *testing.T, st *store.Store, receiver, eventID string) int64 {
	t.Helper()
	return scalarCount(t, st,
		`SELECT count(*) FROM receiver_applied_change WHERE receiver = $1 AND event_id = $2`,
		receiver, eventID)
}

// Given 1 credit refund task for Accounting, when the commit rolls back, then no
// task or refund event survives.
func TestE1dGivenRefundTaskRollsBackThenNoTaskOrRefundEventSurvives(t *testing.T) {
	t.Parallel()
	c := newStepClock(testInstant)
	svc, st, _ := newTestService(t, c)
	installInsertFailureTrigger(t, st, "domain_events_outbox",
		"fail_e1d_rollback_insert", "fail_e1d_rollback_insert")

	_, err := svc.commitCase(t.Context(), refundCase("case-e1d-rollback", "retry-e1d-rollback"))
	requireTrue(t, "rolled-back CommitCase returns error", err != nil)

	requireEqual(t, "clearance_case rows", scalarCount(t, st,
		`SELECT count(*) FROM clearance_case WHERE reference = 'case-e1d-rollback'`), int64(0))
	requireEqual(t, "task_notice rows", scalarCount(t, st,
		`SELECT count(*) FROM task_notice WHERE case_ref = 'case-e1d-rollback'`), int64(0))
	requireEqual(t, "outbox task event rows", scalarCount(t, st,
		`SELECT count(*) FROM domain_events_outbox WHERE event_type = $1`, outbox.TaskEventType), int64(0))
	requireEqual(t, "outbox refund event rows", scalarCount(t, st,
		`SELECT count(*) FROM domain_events_outbox WHERE data->>'task_action' = $1`, ActionRefund), int64(0))
}

func TestE1dTaskEventAppendedInSameNoticeTransaction(t *testing.T) {
	t.Parallel()
	c := newStepClock(testInstant)
	svc, st, _ := newTestService(t, c)

	committed, err := svc.commitCase(t.Context(), refundCase("case-e1d-tx", "retry-e1d-tx"))
	requireNoError(t, "CommitCase", err)
	notice := committed.Tasks[0]
	requireEqual(t, "task rows after commit", scalarCount(t, st, `SELECT count(*) FROM task_notice`), int64(1))
	events := taskOutboxEvents(t, st)
	requireEqual(t, "task events after commit", len(events), 1)
	requireEqual(t, "task event id", events[0].ID, outbox.TaskEventID(notice.IdempotencyKey))

	replay, err := svc.commitCase(t.Context(), refundCase("case-e1d-tx", "retry-e1d-tx"))
	requireNoError(t, "replayed CommitCase", err)
	requireEqual(t, "replayed notice id", replay.Tasks[0].ID, notice.ID)
	requireEqual(t, "task rows after replay", scalarCount(t, st, `SELECT count(*) FROM task_notice`), int64(1))
	requireEqual(t, "task events after replay", len(taskOutboxEvents(t, st)), 1)

	var rolledBackKey string
	err = st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		req := EnqueueRequest{
			CaseRef: "case-e1d-tx", RetryKey: "retry-e1d-tx-rolled-back",
			Destination: DestinationAccounting, Action: ActionRefund,
		}
		rolledBackKey = TaskIdempotencyKey(req.CaseRef, req.RetryKey, req.Destination, req.Action)
		if _, _, enqueueErr := svc.EnqueueTaskTx(ctx, tx, req); enqueueErr != nil {
			return enqueueErr
		}
		return errors.New("deliberate failure before commit")
	})
	requireTrue(t, "deliberate rollback returns error", err != nil)
	requireEqual(t, "task rows after rollback", scalarCount(t, st, `SELECT count(*) FROM task_notice`), int64(1))
	requireEqual(t, "task events after rollback", len(taskOutboxEvents(t, st)), 1)
	requireEqual(t, "rolled-back task event rows", scalarCount(t, st,
		`SELECT count(*) FROM domain_events_outbox WHERE event_id = $1`,
		outbox.TaskEventID(rolledBackKey)), int64(0))
}

func TestE1dTaskEventCarriesVersionedIdentifiers(t *testing.T) {
	t.Parallel()
	c := newStepClock(testInstant)
	svc, st, _ := newTestService(t, c)
	committed, err := svc.commitCase(t.Context(), refundCase("case-e1d-version", "retry-e1d-version"))
	requireNoError(t, "CommitCase", err)
	notice := committed.Tasks[0]
	events := taskOutboxEvents(t, st)
	requireEqual(t, "task event count", len(events), 1)
	event := events[0]
	requireEqual(t, "event schema version", event.Data.SchemaVersion, outbox.TaskEventSchemaVersion)
	requireEqual(t, "event task id", event.Data.TaskID, notice.ID)
	requireEqual(t, "event destination", event.Data.Destination, DestinationAccounting)
	requireEqual(t, "event idempotency key", event.Data.IdempotencyKey, notice.IdempotencyKey)
	requireEqual(t, "event ordering key", event.Data.OrderingKey, TaskOrderingKey(notice.CaseRef))
	requireEqual(t, "event subject is ordering key", event.Subject, TaskOrderingKey(notice.CaseRef))
	requireTrue(t, "event task payload set", event.Data.TaskPayload != nil)
	requireEqual(t, "payload case reference", event.Data.TaskPayload.CaseReference, notice.CaseRef)
	requireEqual(t, "payload action", event.Data.TaskPayload.Action, ActionRefund)
	requireTrue(t, "payload deadline", event.Data.TaskPayload.Deadline.Equal(notice.Deadline))

	task, err := outbox.ReadTaskEvent(event)
	requireNoError(t, "ReadTaskEvent", err)
	requireEqual(t, "read idempotency key", task.IdempotencyKey, notice.IdempotencyKey)
	requireEqual(t, "read ordering key", task.OrderingKey, TaskOrderingKey(notice.CaseRef))

	bad := event
	bad.Data.SchemaVersion = 99
	_, err = outbox.ReadTaskEvent(bad)
	requireErrorContains(t, "ReadTaskEvent unknown version", err, "unsupported task event schema version 99")
	_, err = outbox.DecodeTaskEventPayload([]byte(`{"schema_version":99}`))
	requireErrorContains(t, "DecodeTaskEventPayload unknown version", err,
		"unsupported task event schema version 99")
}

func TestE1dRoutingDispatchesEachDestinationToExactlyOneConsumer(t *testing.T) {
	t.Parallel()
	c := newStepClock(testInstant)
	svc, st, _ := newTestService(t, c)
	tasks := make([]TaskRequest, 0, len(outbox.TaskDestinationNames()))
	for _, destination := range outbox.TaskDestinationNames() {
		tasks = append(tasks, TaskRequest{Destination: destination, Action: ActionRefund})
	}
	committed, err := svc.commitCase(t.Context(), CaseCommand{
		Reference: "case-e1d-route", RetryKey: "retry-e1d-route", Tasks: tasks,
	})
	requireNoError(t, "CommitCase", err)
	requireEqual(t, "committed task count", len(committed.Tasks), len(tasks))

	router, err := NewLocalTaskRouter(st, c)
	requireNoError(t, "NewLocalTaskRouter", err)
	dispatcher := newTaskDispatcher(st, c, taskDeliveryConfig(), router)
	result, err := dispatcher.DispatchDue(t.Context())
	requireNoError(t, "DispatchDue", err)
	requireEqual(t, "acknowledged deliveries", result.Acknowledged, len(tasks))
	requireEqual(t, "failed deliveries", result.Failed, 0)
	requireEqual(t, "dead-lettered deliveries", result.DeadLettered, 0)

	appliedByReceiver := make(map[string]int64, len(tasks))
	for _, notice := range committed.Tasks {
		eventID := outbox.TaskEventID(notice.IdempotencyKey)
		count := appliedCount(t, st, notice.Destination, eventID)
		requireEqual(t, "applied count for "+notice.Destination, count, int64(1))
		appliedByReceiver[notice.Destination] = count
		requireEqual(t, "other receivers for "+notice.Destination, scalarCount(t, st,
			`SELECT count(*) FROM receiver_applied_change WHERE event_id = $1 AND receiver <> $2`,
			eventID, notice.Destination), int64(0))
		record, found, lookupErr := dispatcher.Delivery(t.Context(), notice.Destination, eventID)
		requireNoError(t, "delivery lookup "+notice.Destination, lookupErr)
		requireTrue(t, "delivery found "+notice.Destination, found)
		requireEqual(t, "delivery state "+notice.Destination, record.State, delivery.StateAcknowledged)
	}
	requireEqual(t, "consumers that applied", len(appliedByReceiver), len(tasks))
	requireEqual(t, "total applied rows", scalarCount(t, st,
		`SELECT count(*) FROM receiver_applied_change`), int64(len(tasks)))
}

func TestE1dTaskRouterClosedSetAndUnknownDestinationFailsLoudly(t *testing.T) {
	t.Parallel()
	recorders := make(map[string]delivery.Receiver, len(outbox.TaskDestinationNames()))
	byDestination := make(map[string]*recordingReceiver, len(outbox.TaskDestinationNames()))
	for _, destination := range outbox.TaskDestinationNames() {
		recorder := &recordingReceiver{}
		recorders[destination] = recorder
		byDestination[destination] = recorder
	}
	router, err := NewTaskRouter(recorders)
	requireNoError(t, "NewTaskRouter", err)

	for i, destination := range outbox.TaskDestinationNames() {
		for _, recorder := range byDestination {
			recorder.reset()
		}
		event := makeTaskEvent(destination, "task-route-"+destination, "order-"+destination)
		switch i % 3 {
		case 0:
			err = router.Route(t.Context(), event)
		case 1:
			err = router.Receive(t.Context(), "ignored", event)
		default:
			err = router.Send(t.Context(), "ignored", event)
		}
		requireNoError(t, "route to "+destination, err)
		for _, candidate := range outbox.TaskDestinationNames() {
			want := 0
			if candidate == destination {
				want = 1
			}
			requireEqual(t, "consumer "+candidate+" after routing "+destination,
				byDestination[candidate].count(), want)
		}
	}

	err = router.Route(t.Context(), makeTaskEvent("warehouse", "task-unknown", "order-unknown"))
	requireErrorContains(t, "Route unknown destination", err, "unknown task destination")
	err = router.Route(t.Context(), makeTaskEvent("", "task-missing", "order-missing"))
	requireErrorContains(t, "Route missing destination", err, "missing destination")

	_, err = NewTaskRouter(nil)
	requireErrorContains(t, "NewTaskRouter nil consumers", err, "missing task consumer")
	partial := make(map[string]delivery.Receiver, len(recorders))
	for destination, receiver := range recorders {
		partial[destination] = receiver
	}
	partial["warehouse"] = &recordingReceiver{}
	_, err = NewTaskRouter(partial)
	requireErrorContains(t, "NewTaskRouter unknown consumer", err, "unknown task destination")
	broken := &TaskRouter{consumers: map[string]delivery.Receiver{}}
	err = broken.Route(t.Context(), makeTaskEvent(DestinationFiling, "task-no-consumer", "order-no-consumer"))
	requireErrorContains(t, "Route without consumer", err, "no task consumer")

	_, err = NewTaskConsumer(nil, nil, "warehouse")
	requireErrorContains(t, "NewTaskConsumer unknown destination", err, "unknown task destination")
	consumer, err := NewTaskConsumer(nil, nil, DestinationAccounting)
	requireNoError(t, "NewTaskConsumer valid destination", err)
	requireEqual(t, "consumer destination", consumer.Destination(), DestinationAccounting)
	err = consumer.Receive(t.Context(), DestinationFiling,
		makeTaskEvent(DestinationAccounting, "task-mismatch", "order-mismatch"))
	requireErrorContains(t, "consumer transport destination mismatch", err, "received delivery for destination")
	err = consumer.Receive(t.Context(), DestinationAccounting,
		makeTaskEvent(DestinationFiling, "task-wrong", "order-wrong"))
	requireErrorContains(t, "consumer task destination mismatch", err, "rejected task destination")
	err = consumer.Receive(t.Context(), DestinationAccounting, outbox.Event{})
	requireErrorContains(t, "consumer invalid event", err, "missing event id")
}

func TestE1dDispatcherRejectsUnknownTaskDestination(t *testing.T) {
	t.Parallel()
	c := newStepClock(testInstant)
	_, st, _ := newTestService(t, c)
	event := makeTaskEvent("warehouse", "task-unknown-dispatch", "case:unknown-dispatch")
	data, err := json.Marshal(event.Data)
	requireNoError(t, "marshal data", err)
	envelope, err := json.Marshal(event)
	requireNoError(t, "marshal envelope", err)
	_, err = st.Exec(t.Context(),
		`INSERT INTO domain_events_outbox
		 (event_id, specversion, event_type, source, subject, revision, sequence,
		  event_time, data, envelope)
		 VALUES ($1, $2, $3, $4, $5, 1, 1, $6, $7, $8)`,
		event.ID, event.SpecVersion, event.Type, event.Source, event.Subject,
		event.Time, data, envelope)
	requireNoError(t, "insert unknown destination event", err)
	router, err := NewLocalTaskRouter(st, c)
	requireNoError(t, "NewLocalTaskRouter", err)
	dispatcher := newTaskDispatcher(st, c, taskDeliveryConfig(), router)
	_, err = dispatcher.DispatchDue(t.Context())
	requireErrorContains(t, "DispatchDue unknown destination", err,
		"unknown or unconfigured destination")
}

// Given 1 committed refund task, when Accounting loses its first acknowledgement
// and delivery resumes, then it applies the task once and acknowledges the same
// key.
func TestE1dGivenAccountingLosesFirstAckThenAppliesOnceWithSameKey(t *testing.T) {
	t.Parallel()
	c := newStepClock(testInstant)
	svc, st, _ := newTestService(t, c)
	committed, err := svc.commitCase(t.Context(), refundCase("case-e1d-lost-ack", "retry-e1d-lost-ack"))
	requireNoError(t, "CommitCase", err)
	notice := committed.Tasks[0]
	eventID := outbox.TaskEventID(notice.IdempotencyKey)

	var accounting *scriptedReceiver
	consumers := newConsumerMap(t, st, c, func(destination string, inner delivery.Receiver) delivery.Receiver {
		if destination != DestinationAccounting {
			return inner
		}
		accounting = &scriptedReceiver{inner: inner, loseAckCall: 1}
		return accounting
	})
	router, err := NewTaskRouter(consumers)
	requireNoError(t, "NewTaskRouter", err)
	cfg := taskDeliveryConfig()
	cfg.RetryBase = 30 * time.Second
	dispatcher := newTaskDispatcher(st, c, cfg, router)

	first, err := dispatcher.DispatchDue(t.Context())
	requireNoError(t, "first DispatchDue", err)
	requireEqual(t, "first acknowledged", first.Acknowledged, 0)
	requireEqual(t, "first failed", first.Failed, 1)
	requireEqual(t, "first applied count", appliedCount(t, st, DestinationAccounting, eventID), int64(1))
	calls, _, keys := accounting.snapshot()
	requireEqual(t, "first consumer calls", calls, 1)
	requireEqual(t, "first delivered key", keys[0], notice.IdempotencyKey)

	c.Advance(31 * time.Second)
	second, err := dispatcher.DispatchDue(t.Context())
	requireNoError(t, "second DispatchDue", err)
	requireEqual(t, "second acknowledged", second.Acknowledged, 1)
	requireEqual(t, "second failed", second.Failed, 0)
	requireEqual(t, "applied count after resume", appliedCount(t, st, DestinationAccounting, eventID), int64(1))
	calls, eventIDs, keys := accounting.snapshot()
	requireEqual(t, "consumer calls after resume", calls, 2)
	requireEqual(t, "re-presented idempotency key", keys[1], notice.IdempotencyKey)
	requireTrue(t, "same delivery key on retry", keys[0] == keys[1])
	requireTrue(t, "same event id on retry", eventIDs[0] == eventID && eventIDs[1] == eventID)

	record, found, err := dispatcher.Delivery(t.Context(), DestinationAccounting, eventID)
	requireNoError(t, "delivery lookup", err)
	requireTrue(t, "delivery found", found)
	requireEqual(t, "delivery state", record.State, delivery.StateAcknowledged)
	requireEqual(t, "delivery event key", record.EventID, eventID)
	requireEqual(t, "delivery attempts", record.Attempts, 2)

	history, err := dispatcher.Attempts(t.Context(), DestinationAccounting, eventID)
	requireNoError(t, "attempt history", err)
	requireEqual(t, "attempt history length", len(history), 2)
	requireEqual(t, "first attempt outcome", history[0].Outcome, delivery.OutcomeFailed)
	requireEqual(t, "second attempt outcome", history[1].Outcome, delivery.OutcomeAcknowledged)
	requireEqual(t, "first attempt key", history[0].EventID, eventID)
	requireEqual(t, "acknowledgement carries original key", history[1].EventID, eventID)
	events := taskOutboxEvents(t, st)
	task, err := outbox.ReadTaskEvent(events[0])
	requireNoError(t, "ReadTaskEvent", err)
	requireEqual(t, "outbox key matches acknowledgement", task.IdempotencyKey, notice.IdempotencyKey)
}

func TestE1dRetryUntilAcknowledgedWithSameKey(t *testing.T) {
	t.Parallel()
	c := newStepClock(testInstant)
	svc, st, _ := newTestService(t, c)
	committed, err := svc.commitCase(t.Context(), refundCase("case-e1d-retry", "retry-e1d-retry"))
	requireNoError(t, "CommitCase", err)
	notice := committed.Tasks[0]
	eventID := outbox.TaskEventID(notice.IdempotencyKey)

	var accounting *scriptedReceiver
	consumers := newConsumerMap(t, st, c, func(destination string, inner delivery.Receiver) delivery.Receiver {
		if destination != DestinationAccounting {
			return inner
		}
		accounting = &scriptedReceiver{inner: inner, failCalls: 2}
		return accounting
	})
	router, err := NewTaskRouter(consumers)
	requireNoError(t, "NewTaskRouter", err)
	cfg := taskDeliveryConfig()
	cfg.MaxAttempts = 3
	cfg.RetryBase = 30 * time.Second
	dispatcher := newTaskDispatcher(st, c, cfg, router)

	first, err := dispatcher.DispatchDue(t.Context())
	requireNoError(t, "attempt 1", err)
	requireEqual(t, "attempt 1 failed", first.Failed, 1)
	c.Advance(30 * time.Second)
	second, err := dispatcher.DispatchDue(t.Context())
	requireNoError(t, "attempt 2", err)
	requireEqual(t, "attempt 2 failed", second.Failed, 1)
	c.Advance(60 * time.Second)
	third, err := dispatcher.DispatchDue(t.Context())
	requireNoError(t, "attempt 3", err)
	requireEqual(t, "attempt 3 acknowledged", third.Acknowledged, 1)

	calls, eventIDs, keys := accounting.snapshot()
	requireEqual(t, "consumer calls", calls, 3)
	for i := range keys {
		requireEqual(t, "retry key", keys[i], notice.IdempotencyKey)
		requireEqual(t, "retry event id", eventIDs[i], eventID)
	}
	requireEqual(t, "applied count", appliedCount(t, st, DestinationAccounting, eventID), int64(1))
	history, err := dispatcher.Attempts(t.Context(), DestinationAccounting, eventID)
	requireNoError(t, "attempt history", err)
	requireEqual(t, "history length", len(history), 3)
	requireEqual(t, "history outcome 1", history[0].Outcome, delivery.OutcomeFailed)
	requireEqual(t, "history outcome 2", history[1].Outcome, delivery.OutcomeFailed)
	requireEqual(t, "history outcome 3", history[2].Outcome, delivery.OutcomeAcknowledged)

	final, err := dispatcher.DispatchDue(t.Context())
	requireNoError(t, "after acknowledgement", err)
	requireEqual(t, "no further deliveries", len(final.Deliveries), 0)
}

func TestE1dExhaustedDeliveryDeadLettersAndRecoveryAppliesOnceWithSameKey(t *testing.T) {
	t.Parallel()
	c := newStepClock(testInstant)
	svc, st, _ := newTestService(t, c)
	committed, err := svc.commitCase(t.Context(), refundCase("case-e1d-dlq", "retry-e1d-dlq"))
	requireNoError(t, "CommitCase", err)
	notice := committed.Tasks[0]
	eventID := outbox.TaskEventID(notice.IdempotencyKey)

	var accounting *scriptedReceiver
	consumers := newConsumerMap(t, st, c, func(destination string, inner delivery.Receiver) delivery.Receiver {
		if destination != DestinationAccounting {
			return inner
		}
		accounting = &scriptedReceiver{inner: inner, failCalls: 10}
		return accounting
	})
	router, err := NewTaskRouter(consumers)
	requireNoError(t, "NewTaskRouter", err)
	cfg := taskDeliveryConfig()
	cfg.MaxAttempts = 1
	dispatcher := newTaskDispatcher(st, c, cfg, router)

	first, err := dispatcher.DispatchDue(t.Context())
	requireNoError(t, "dead-letter dispatch", err)
	requireEqual(t, "dead-lettered count", first.DeadLettered, 1)
	requireEqual(t, "applied before recovery", appliedCount(t, st, DestinationAccounting, eventID), int64(0))
	record, found, err := dispatcher.Delivery(t.Context(), DestinationAccounting, eventID)
	requireNoError(t, "dead-letter delivery lookup", err)
	requireTrue(t, "dead-letter delivery found", found)
	requireEqual(t, "dead-letter state", record.State, delivery.StateDeadLettered)
	letters, err := dispatcher.ListDeadLetters(t.Context(), DestinationAccounting)
	requireNoError(t, "list dead letters", err)
	requireEqual(t, "unresolved dead letters", len(letters), 1)
	requireEqual(t, "dead-letter event", letters[0].EventID, eventID)

	accounting.setFailCalls(0)
	requeued, err := dispatcher.RequeueDeadLetter(t.Context(), DestinationAccounting, eventID)
	requireNoError(t, "requeue dead letter", err)
	requireTrue(t, "requeue returned true", requeued)
	requeued, err = dispatcher.RequeueDeadLetter(t.Context(), DestinationAccounting, eventID)
	requireNoError(t, "second requeue", err)
	requireTrue(t, "second requeue returned false", !requeued)
	lookup, found, err := dispatcher.LookupDeadLetter(t.Context(), DestinationAccounting, eventID)
	requireNoError(t, "lookup recovered dead letter", err)
	requireTrue(t, "recovered dead letter found", found)
	requireTrue(t, "recovery marker set", lookup.RecoveredAt != nil && lookup.RecoveryAction == "requeued")

	second, err := dispatcher.DispatchDue(t.Context())
	requireNoError(t, "recovery dispatch", err)
	requireEqual(t, "recovered acknowledged", second.Acknowledged, 1)
	requireEqual(t, "applied after recovery", appliedCount(t, st, DestinationAccounting, eventID), int64(1))
	calls, eventIDs, keys := accounting.snapshot()
	requireEqual(t, "consumer calls across recovery", calls, 2)
	requireTrue(t, "recovery re-presented same idempotency key",
		keys[0] == notice.IdempotencyKey && keys[1] == notice.IdempotencyKey)
	requireTrue(t, "recovery reused same event key", eventIDs[0] == eventID && eventIDs[1] == eventID)
	record, found, err = dispatcher.Delivery(t.Context(), DestinationAccounting, eventID)
	requireNoError(t, "delivery after recovery", err)
	requireTrue(t, "delivery after recovery found", found)
	requireEqual(t, "delivery after recovery state", record.State, delivery.StateAcknowledged)
}

func TestE1dDeadLetterRecoveryPreservesOrderingByOrderingKey(t *testing.T) {
	t.Parallel()
	c := newStepClock(testInstant)
	svc, st, _ := newTestService(t, c)
	committed, err := svc.commitCase(t.Context(), CaseCommand{
		Reference: "case-e1d-order", RetryKey: "retry-e1d-order",
		Tasks: []TaskRequest{
			{Destination: DestinationAccounting, Action: ActionRefund},
			{Destination: DestinationAccounting, Action: "refund_adjustment"},
		},
	})
	requireNoError(t, "CommitCase", err)
	requireEqual(t, "ordered tasks", len(committed.Tasks), 2)
	firstTask, secondTask := committed.Tasks[0], committed.Tasks[1]
	firstEventID := outbox.TaskEventID(firstTask.IdempotencyKey)
	secondEventID := outbox.TaskEventID(secondTask.IdempotencyKey)
	requireEqual(t, "shared ordering key", TaskOrderingKey(firstTask.CaseRef), TaskOrderingKey(secondTask.CaseRef))

	events := taskOutboxEvents(t, st)
	requireEqual(t, "task event count", len(events), 2)
	requireEqual(t, "first event sequence", events[0].Sequence, 1)
	requireEqual(t, "second event sequence", events[1].Sequence, 2)
	requireTrue(t, "events share ordering key", events[0].Data.OrderingKey == events[1].Data.OrderingKey)

	var dispatcher *delivery.Dispatcher
	var mu sync.Mutex
	secondSawFirstAcknowledged := false
	var accounting *scriptedReceiver
	consumers := newConsumerMap(t, st, c, func(destination string, inner delivery.Receiver) delivery.Receiver {
		if destination != DestinationAccounting {
			return inner
		}
		accounting = &scriptedReceiver{
			inner:     inner,
			failCalls: 10,
			onEvent: func(event outbox.Event) {
				if event.ID != secondEventID {
					return
				}
				record, found, lookupErr := dispatcher.Delivery(
					t.Context(), DestinationAccounting, firstEventID)
				mu.Lock()
				secondSawFirstAcknowledged = lookupErr == nil && found &&
					record.State == delivery.StateAcknowledged
				mu.Unlock()
			},
		}
		return accounting
	})
	router, err := NewTaskRouter(consumers)
	requireNoError(t, "NewTaskRouter", err)
	cfg := taskDeliveryConfig()
	cfg.MaxAttempts = 1
	dispatcher = newTaskDispatcher(st, c, cfg, router)

	first, err := dispatcher.DispatchDue(t.Context())
	requireNoError(t, "dead-letter first dispatch", err)
	requireEqual(t, "first dead lettered", first.DeadLettered, 1)
	calls, _, _ := accounting.snapshot()
	requireEqual(t, "only first event attempted", calls, 1)
	secondRecord, found, err := dispatcher.Delivery(t.Context(), DestinationAccounting, secondEventID)
	requireNoError(t, "second delivery lookup", err)
	requireTrue(t, "second delivery found", found)
	requireEqual(t, "second delivery state while blocked", secondRecord.State, delivery.StatePending)
	requireEqual(t, "second delivery attempts while blocked", secondRecord.Attempts, 0)

	accounting.setFailCalls(0)
	requeued, err := dispatcher.RequeueDeadLetter(t.Context(), DestinationAccounting, firstEventID)
	requireNoError(t, "requeue first event", err)
	requireTrue(t, "requeue first returned true", requeued)
	result, err := dispatcher.DispatchDue(t.Context())
	requireNoError(t, "drain after recovery", err)
	requireEqual(t, "drained acknowledged", result.Acknowledged, 2)

	mu.Lock()
	sawFirst := secondSawFirstAcknowledged
	mu.Unlock()
	requireTrue(t, "second delivered only after recovered first acknowledged", sawFirst)
	_, eventIDs, keys := accounting.snapshot()
	requireEqual(t, "attempted event sequence", len(eventIDs), 3)
	requireEqual(t, "first attempt event", eventIDs[0], firstEventID)
	requireEqual(t, "recovered attempt event", eventIDs[1], firstEventID)
	requireEqual(t, "second event attempt", eventIDs[2], secondEventID)
	requireEqual(t, "recovered key matches original", keys[1], firstTask.IdempotencyKey)
	requireEqual(t, "second key matches original", keys[2], secondTask.IdempotencyKey)
	requireEqual(t, "first applied once", appliedCount(t, st, DestinationAccounting, firstEventID), int64(1))
	requireEqual(t, "second applied once", appliedCount(t, st, DestinationAccounting, secondEventID), int64(1))
}
