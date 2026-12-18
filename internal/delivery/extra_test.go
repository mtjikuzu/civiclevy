package delivery

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestDeliveryConfig(t *testing.T) {
	t.Parallel()
	def := DefaultConfig()
	if def.MaxAttempts != 3 || def.RetryBase != time.Minute || def.RetryMax != 15*time.Minute ||
		def.LeaseDuration != 30*time.Second || def.PollInterval != time.Second {
		t.Fatalf("default config = %+v", def)
	}
	if got := (Config{}).normalized(); got.MaxAttempts != 3 || got.RetryBase != time.Minute ||
		got.LeaseDuration != 30*time.Second || got.PollInterval != time.Second {
		t.Fatalf("normalized zero config = %+v", got)
	}
	base := Config{RetryBase: 10 * time.Second}
	if got := base.RetryDelay(0); got != 10*time.Second {
		t.Fatalf("retry delay attempt 0 = %v", got)
	}
	if got := base.RetryDelay(1); got != 10*time.Second {
		t.Fatalf("retry delay attempt 1 = %v", got)
	}
	if got := base.RetryDelay(2); got != 20*time.Second {
		t.Fatalf("retry delay attempt 2 = %v", got)
	}
	if got := base.RetryDelay(3); got != 40*time.Second {
		t.Fatalf("retry delay attempt 3 = %v", got)
	}
	capped := Config{RetryBase: 10 * time.Second, RetryMax: 25 * time.Second}
	if got := capped.RetryDelay(2); got != 20*time.Second {
		t.Fatalf("capped retry delay attempt 2 = %v", got)
	}
	if got := capped.RetryDelay(3); got != 25*time.Second {
		t.Fatalf("capped retry delay attempt 3 = %v", got)
	}
	if got := capped.RetryDelay(10); got != 25*time.Second {
		t.Fatalf("capped retry delay attempt 10 = %v", got)
	}
	overflowBase := Config{RetryBase: time.Duration(math.MaxInt64/2 + 1)}
	if got := overflowBase.RetryDelay(2); got != overflowBase.RetryBase {
		t.Fatalf("overflow retry delay = %v, want %v", got, overflowBase.RetryBase)
	}
	overflowCapped := Config{RetryBase: time.Duration(math.MaxInt64/2 + 1), RetryMax: time.Duration(math.MaxInt64)}
	if got := overflowCapped.RetryDelay(2); got != overflowCapped.RetryMax {
		t.Fatalf("overflow capped retry delay = %v, want %v", got, overflowCapped.RetryMax)
	}

	cfg, err := ConfigFromEnv(nil)
	if err != nil || cfg != def {
		t.Fatalf("ConfigFromEnv(nil) = %+v err=%v", cfg, err)
	}
	values := map[string]string{
		"CIVICLEVY_DELIVERY_MAX_ATTEMPTS":   "5",
		"CIVICLEVY_DELIVERY_RETRY_BASE":     "2s",
		"CIVICLEVY_DELIVERY_RETRY_MAX":      "20s",
		"CIVICLEVY_DELIVERY_LEASE_DURATION": "3s",
		"CIVICLEVY_DELIVERY_POLL_INTERVAL":  "4s",
	}
	cfg, err = ConfigFromEnv(func(key string) string { return values[key] })
	if err != nil {
		t.Fatalf("ConfigFromEnv overrides: %v", err)
	}
	if cfg.MaxAttempts != 5 || cfg.RetryBase != 2*time.Second || cfg.RetryMax != 20*time.Second ||
		cfg.LeaseDuration != 3*time.Second || cfg.PollInterval != 4*time.Second {
		t.Fatalf("overridden config = %+v", cfg)
	}
	zeroCap, err := ConfigFromEnv(func(key string) string {
		if key == "CIVICLEVY_DELIVERY_RETRY_MAX" {
			return "0s"
		}
		return ""
	})
	if err != nil || zeroCap.RetryMax != 0 {
		t.Fatalf("zero retry max config = %+v err=%v", zeroCap, err)
	}

	invalid := []struct {
		name string
		env  map[string]string
	}{
		{name: "max attempts", env: map[string]string{"CIVICLEVY_DELIVERY_MAX_ATTEMPTS": "0"}},
		{name: "max attempts parse", env: map[string]string{"CIVICLEVY_DELIVERY_MAX_ATTEMPTS": "many"}},
		{name: "retry base", env: map[string]string{"CIVICLEVY_DELIVERY_RETRY_BASE": "bad"}},
		{name: "retry base zero", env: map[string]string{"CIVICLEVY_DELIVERY_RETRY_BASE": "0s"}},
		{name: "retry max", env: map[string]string{"CIVICLEVY_DELIVERY_RETRY_MAX": "bad"}},
		{name: "retry max negative", env: map[string]string{"CIVICLEVY_DELIVERY_RETRY_MAX": "-1s"}},
		{name: "lease duration", env: map[string]string{"CIVICLEVY_DELIVERY_LEASE_DURATION": "0s"}},
		{name: "poll interval", env: map[string]string{"CIVICLEVY_DELIVERY_POLL_INTERVAL": "bad"}},
		{name: "retry max below base", env: map[string]string{
			"CIVICLEVY_DELIVERY_RETRY_BASE": "30s", "CIVICLEVY_DELIVERY_RETRY_MAX": "10s"}},
	}
	for _, tt := range invalid {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := ConfigFromEnv(func(key string) string { return tt.env[key] }); err == nil {
				t.Fatalf("ConfigFromEnv(%s) = nil error, want error", tt.name)
			}
		})
	}
}

func TestLocalReceiverApplyRollbackAndDuplicate(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	c := newTestClock(testInstant)
	event := commitEvent(t, st, transition("receiver-subject", "application_submitted", "draft", "submitted"))

	applyCalls := 0
	fail := true
	receiver := NewLocalReceiver(st, c, WithApply(func(context.Context, pgx.Tx, string, outbox.Event) error {
		applyCalls++
		if fail {
			return errors.New("apply failed")
		}
		return nil
	}))
	if err := receiver.Receive(t.Context(), "local", event); err == nil ||
		!strings.Contains(err.Error(), "apply failed") {
		t.Fatalf("Receive with failing apply = %v, want apply error", err)
	}
	if applyCalls != 1 {
		t.Fatalf("apply calls after failure = %d, want 1", applyCalls)
	}
	if got := scalarCount(t, st,
		`SELECT count(*) FROM delivery_receiver_dedup WHERE receiver = 'local' AND event_id = $1`,
		event.ID); got != 0 {
		t.Fatalf("dedup rows after rollback = %d, want 0", got)
	}
	fail = false
	if err := receiver.Receive(t.Context(), "local", event); err != nil {
		t.Fatalf("Receive after apply fixed: %v", err)
	}
	if applyCalls != 2 {
		t.Fatalf("apply calls after success = %d, want 2", applyCalls)
	}
	if err := receiver.Receive(t.Context(), "local", event); err != nil {
		t.Fatalf("duplicate Receive: %v", err)
	}
	if applyCalls != 2 {
		t.Fatalf("apply calls after duplicate = %d, want 2", applyCalls)
	}

	fallbackEvent := commitEvent(t, st, transition("fallback-subject", "application_submitted", "draft", "submitted"))
	fallback := NewLocalReceiver(st, c, WithReceiverName("fallback"),
		WithApply(func(context.Context, pgx.Tx, string, outbox.Event) error { return nil }))
	if err := fallback.Receive(t.Context(), "", fallbackEvent); err != nil {
		t.Fatalf("fallback receiver Receive: %v", err)
	}
	if got := scalarCount(t, st,
		`SELECT count(*) FROM delivery_receiver_dedup WHERE receiver = 'fallback' AND event_id = $1`,
		fallbackEvent.ID); got != 1 {
		t.Fatalf("fallback dedup rows = %d, want 1", got)
	}
	if err := fallback.Receive(t.Context(), "local", outbox.Event{}); err == nil {
		t.Fatal("Receive without event id = nil, want error")
	}
	if err := NewLocalReceiver(nil, c).Receive(t.Context(), "local", event); err == nil {
		t.Fatal("Receive without store = nil, want error")
	}
	if err := (ReceiverSender{}).Send(t.Context(), "local", event); err == nil {
		t.Fatal("ReceiverSender without receiver = nil, want error")
	}
}

func TestQueriesAndDispatcherWithoutStore(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	c := newTestClock(testInstant)
	dispatcher := NewDispatcher(st, c, testConfig(), map[string]Sender{})
	if _, found, err := dispatcher.Delivery(t.Context(), "local", "missing"); err != nil || found {
		t.Fatalf("missing delivery found=%v err=%v", found, err)
	}
	if rows, err := dispatcher.ListDeliveries(t.Context(), "local"); err != nil || len(rows) != 0 {
		t.Fatalf("empty deliveries = %+v err=%v", rows, err)
	}
	if rows, err := dispatcher.Attempts(t.Context(), "local", "missing"); err != nil || len(rows) != 0 {
		t.Fatalf("empty attempts = %+v err=%v", rows, err)
	}
	if rows, err := dispatcher.ListDeadLetters(t.Context(), ""); err != nil || len(rows) != 0 {
		t.Fatalf("empty dead letters = %+v err=%v", rows, err)
	}
	if _, found, err := dispatcher.LookupDeadLetter(t.Context(), "local", "missing"); err != nil || found {
		t.Fatalf("missing dead letter found=%v err=%v", found, err)
	}
	if requeued, err := dispatcher.RequeueDeadLetter(t.Context(), "local", "missing"); err != nil || requeued {
		t.Fatalf("missing requeue = %v err=%v", requeued, err)
	}
	result, err := dispatcher.DispatchDue(t.Context())
	if err != nil || len(result.Deliveries) != 0 {
		t.Fatalf("no-destination DispatchDue = %+v err=%v", result, err)
	}

	broken := NewDispatcher(nil, c, testConfig(), map[string]Sender{"local": SenderFunc(
		func(context.Context, string, outbox.Event) error { return nil })})
	if _, err := broken.DispatchDue(t.Context()); err == nil {
		t.Fatal("DispatchDue without store = nil, want error")
	}
	if _, _, err := broken.Delivery(t.Context(), "local", "x"); err == nil {
		t.Fatal("Delivery without store = nil, want error")
	}
	if _, err := broken.ListDeliveries(t.Context(), ""); err == nil {
		t.Fatal("ListDeliveries without store = nil, want error")
	}
	if _, err := broken.Attempts(t.Context(), "local", "x"); err == nil {
		t.Fatal("Attempts without store = nil, want error")
	}
	if _, err := broken.ListDeadLetters(t.Context(), ""); err == nil {
		t.Fatal("ListDeadLetters without store = nil, want error")
	}
	if _, _, err := broken.LookupDeadLetter(t.Context(), "local", "x"); err == nil {
		t.Fatal("LookupDeadLetter without store = nil, want error")
	}
	if _, err := broken.RequeueDeadLetter(t.Context(), "local", "x"); err == nil {
		t.Fatal("RequeueDeadLetter without store = nil, want error")
	}
}

func TestNilSenderRecordsFailureAndLogs(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	c := newTestClock(testInstant)
	event := commitEvent(t, st, transition("nil-sender-subject", "application_submitted", "draft", "submitted"))
	var logs bytes.Buffer
	dispatcher := NewDispatcher(st, c, testConfig(), map[string]Sender{"broken": nil},
		WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	result, err := dispatcher.DispatchDue(t.Context())
	if err != nil || result.Failed != 1 {
		t.Fatalf("nil sender dispatch result=%+v err=%v", result, err)
	}
	record, found, err := dispatcher.Delivery(t.Context(), "broken", event.ID)
	if err != nil || !found || record.State != StatePending ||
		!strings.Contains(record.LastError, "sender unavailable") {
		t.Fatalf("nil sender delivery = %+v found=%v err=%v", record, found, err)
	}
	if !strings.Contains(logs.String(), "event delivery attempt failed") {
		t.Fatalf("delivery failure log = %q", logs.String())
	}
	withNilLogger := NewDispatcher(st, c, testConfig(), map[string]Sender{}, WithLogger(nil))
	if withNilLogger.logger == nil {
		t.Fatal("WithLogger(nil) cleared logger")
	}
}

func TestRunDispatchesAndStopsOnCancellation(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	c := newTestClock(testInstant)
	event := commitEvent(t, st, transition("run-subject", "application_submitted", "draft", "submitted"))
	delivered := make(chan outbox.Event, 1)
	cfg := testConfig()
	cfg.PollInterval = 5 * time.Millisecond
	dispatcher := NewDispatcher(st, c, cfg, map[string]Sender{"local": SenderFunc(
		func(_ context.Context, _ string, ev outbox.Event) error {
			select {
			case delivered <- ev:
			default:
			}
			return nil
		})})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		dispatcher.Run(ctx)
		close(done)
	}()
	select {
	case got := <-delivered:
		if got.ID != event.ID {
			t.Fatalf("delivered event = %s, want %s", got.ID, event.ID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not dispatch the committed event")
	}
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop after cancellation")
	}
}

func TestDispatchAndLogRecordsPassErrors(t *testing.T) {
	t.Parallel()
	c := newTestClock(testInstant)
	var logs bytes.Buffer
	dispatcher := NewDispatcher(nil, c, testConfig(), map[string]Sender{"local": SenderFunc(
		func(context.Context, string, outbox.Event) error { return nil })},
		WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	dispatcher.dispatchAndLog(t.Context())
	if !strings.Contains(logs.String(), "event delivery pass failed") {
		t.Fatalf("error log = %q", logs.String())
	}
}

func TestRequeueDeadLetterRejectsInconsistentState(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	c := newTestClock(testInstant)
	event := commitEvent(t, st, transition("inconsistent-subject", "application_submitted", "draft", "submitted"))
	cfg := testConfig()
	cfg.MaxAttempts = 1
	dispatcher := NewDispatcher(st, c, cfg, map[string]Sender{"local": SenderFunc(
		func(context.Context, string, outbox.Event) error { return errors.New("fail") })})
	if _, err := dispatcher.DispatchDue(t.Context()); err != nil {
		t.Fatalf("DispatchDue: %v", err)
	}
	if _, err := st.Exec(t.Context(),
		`UPDATE event_delivery SET state = 'pending', next_attempt_at = $2, dead_lettered_at = NULL
		 WHERE destination = 'local' AND event_id = $1`, event.ID, testInstant); err != nil {
		t.Fatalf("force inconsistent delivery state: %v", err)
	}
	if _, err := dispatcher.RequeueDeadLetter(t.Context(), "local", event.ID); err == nil {
		t.Fatal("RequeueDeadLetter on inconsistent state = nil, want error")
	}
}
