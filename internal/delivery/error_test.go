package delivery

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestConstructorClockDefaultsAndEmptyMaterialize(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	dispatcher := NewDispatcher(nil, nil, Config{}, nil)
	if dispatcher.clock == nil {
		t.Fatal("NewDispatcher(nil clock) left clock nil")
	}
	if dispatcher.cfg != (Config{}).normalized() {
		t.Fatalf("config = %+v", dispatcher.cfg)
	}
	if err := dispatcher.materialize(t.Context(), testInstant); err != nil {
		t.Fatalf("materialize with no destinations: %v", err)
	}
	if got := (Config{}).RetryDelay(1); got != time.Minute {
		t.Fatalf("zero config retry delay = %v", got)
	}
	receiver := NewLocalReceiver(st, nil)
	if receiver.clock == nil {
		t.Fatal("NewLocalReceiver(nil clock) left clock nil")
	}
}

func TestClosedStoreReturnsErrors(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	c := newTestClock(testInstant)
	dispatcher := NewDispatcher(st, c, testConfig(), map[string]Sender{"local": SenderFunc(
		func(context.Context, string, outbox.Event) error { return nil })})
	st.Close()

	if err := dispatcher.materialize(t.Context(), testInstant); err == nil {
		t.Fatal("materialize on closed store = nil, want error")
	}
	if _, err := dispatcher.DispatchDue(t.Context()); err == nil {
		t.Fatal("DispatchDue on closed store = nil, want error")
	}
	if _, _, err := dispatcher.Delivery(t.Context(), "local", "missing"); err == nil {
		t.Fatal("Delivery on closed store = nil, want error")
	}
	if _, err := dispatcher.ListDeliveries(t.Context(), "local"); err == nil {
		t.Fatal("ListDeliveries on closed store = nil, want error")
	}
	if _, err := dispatcher.Attempts(t.Context(), "local", "missing"); err == nil {
		t.Fatal("Attempts on closed store = nil, want error")
	}
	if _, err := dispatcher.ListDeadLetters(t.Context(), "local"); err == nil {
		t.Fatal("ListDeadLetters on closed store = nil, want error")
	}
	if _, _, err := dispatcher.LookupDeadLetter(t.Context(), "local", "missing"); err == nil {
		t.Fatal("LookupDeadLetter on closed store = nil, want error")
	}
	if _, err := dispatcher.RequeueDeadLetter(t.Context(), "local", "missing"); err == nil {
		t.Fatal("RequeueDeadLetter on closed store = nil, want error")
	}
}

func TestClaimDecodeErrorIsReturned(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	c := newTestClock(testInstant)
	event := commitEvent(t, st, transition("decode-subject", "application_submitted", "draft", "submitted"))
	if _, err := st.Exec(t.Context(),
		`UPDATE domain_events_outbox SET envelope = '123'::jsonb WHERE event_id = $1`, event.ID); err != nil {
		t.Fatalf("corrupt envelope: %v", err)
	}
	dispatcher := NewDispatcher(st, c, testConfig(), map[string]Sender{"local": SenderFunc(
		func(context.Context, string, outbox.Event) error { return nil })})
	if _, err := dispatcher.DispatchDue(t.Context()); err == nil ||
		!strings.Contains(err.Error(), "decode event envelope") {
		t.Fatalf("DispatchDue with corrupt envelope = %v, want decode error", err)
	}
}

func TestAttemptInsertErrorsReturned(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name     string
		sendFail bool
	}{
		{name: "acknowledge attempt insert", sendFail: false},
		{name: "failed attempt insert", sendFail: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			st := storetest.New(t)
			c := newTestClock(testInstant)
			commitEvent(t, st, transition("attempt-error-subject", "application_submitted", "draft", "submitted"))
			createFailTrigger(t, st, "event_delivery_attempt", "INSERT", "fail_attempt_insert")
			dispatcher := NewDispatcher(st, c, testConfig(), map[string]Sender{"local": SenderFunc(
				func(context.Context, string, outbox.Event) error {
					if tt.sendFail {
						return errors.New("send failed")
					}
					return nil
				})})
			if _, err := dispatcher.DispatchDue(t.Context()); err == nil ||
				!strings.Contains(err.Error(), "record event delivery attempt") {
				t.Fatalf("DispatchDue = %v, want attempt insert error", err)
			}
		})
	}
}

func TestLeaseLostResultsAreIgnored(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name        string
		maxAttempts int
		sendFail    bool
	}{
		{name: "acknowledge lease lost", maxAttempts: 3, sendFail: false},
		{name: "retry lease lost", maxAttempts: 3, sendFail: true},
		{name: "dead-letter lease lost", maxAttempts: 1, sendFail: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			st := storetest.New(t)
			c := newTestClock(testInstant)
			event := commitEvent(t, st, transition("lease-lost-subject", "application_submitted", "draft", "submitted"))
			cfg := testConfig()
			cfg.MaxAttempts = tt.maxAttempts
			sender := SenderFunc(func(ctx context.Context, destination string, ev outbox.Event) error {
				if _, err := st.Exec(ctx,
					`UPDATE event_delivery SET lease_owner = 'other-owner', lease_token = 'other-token'
					 WHERE destination = $1 AND event_id = $2`, destination, ev.ID); err != nil {
					return err
				}
				if tt.sendFail {
					return errors.New("send failed")
				}
				return nil
			})
			dispatcher := NewDispatcher(st, c, cfg, map[string]Sender{"local": sender})
			result, err := dispatcher.DispatchDue(t.Context())
			if err != nil {
				t.Fatalf("DispatchDue: %v", err)
			}
			if result.Acknowledged != 0 || result.Failed != 0 || result.DeadLettered != 0 {
				t.Fatalf("lease-lost result = %+v", result)
			}
			record, found, err := dispatcher.Delivery(t.Context(), "local", event.ID)
			if err != nil || !found || record.LeaseToken != "other-token" {
				t.Fatalf("delivery after lease loss = %+v found=%v err=%v", record, found, err)
			}
		})
	}
}

func TestFailureWriteErrorsReturned(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name        string
		maxAttempts int
		table       string
		timing      string
		condition   string
	}{
		{name: "retry_update", maxAttempts: 3, table: "event_delivery", timing: "UPDATE", condition: "NEW.state <> 'claimed'"},
		{name: "dead_update", maxAttempts: 1, table: "event_delivery", timing: "UPDATE", condition: "NEW.state <> 'claimed'"},
		{name: "dead_insert", maxAttempts: 1, table: "event_dead_letter", timing: "INSERT"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			st := storetest.New(t)
			c := newTestClock(testInstant)
			commitEvent(t, st, transition("write-error-subject", "application_submitted", "draft", "submitted"))
			createFailTriggerWhen(t, st, tt.table, tt.timing, "fail_write", tt.condition)
			cfg := testConfig()
			cfg.MaxAttempts = tt.maxAttempts
			dispatcher := NewDispatcher(st, c, cfg, map[string]Sender{"local": SenderFunc(
				func(context.Context, string, outbox.Event) error {
					return errors.New("send failed")
				})})
			if _, err := dispatcher.DispatchDue(t.Context()); err == nil {
				t.Fatalf("DispatchDue with failing %s = nil, want error", tt.table)
			}
		})
	}
}

func TestRequeueDeadLetterInternalErrors(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name    string
		table   string
		timing  string
		wantMsg string
	}{
		{name: "lookup error", table: "event_dead_letter", timing: "", wantMsg: "load unresolved dead letter"},
		{name: "resolve error", table: "event_dead_letter", timing: "UPDATE", wantMsg: "resolve dead letter"},
		{name: "delivery update error", table: "event_delivery", timing: "UPDATE", wantMsg: "requeue dead-lettered delivery"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			st := storetest.New(t)
			c := newTestClock(testInstant)
			event := commitEvent(t, st, transition("requeue-error-subject", "application_submitted", "draft", "submitted"))
			cfg := testConfig()
			cfg.MaxAttempts = 1
			dispatcher := NewDispatcher(st, c, cfg, map[string]Sender{"local": SenderFunc(
				func(context.Context, string, outbox.Event) error { return errors.New("fail") })})
			if _, err := dispatcher.DispatchDue(t.Context()); err != nil {
				t.Fatalf("DispatchDue: %v", err)
			}
			if tt.timing == "" {
				if _, err := st.Exec(t.Context(), `ALTER TABLE event_dead_letter RENAME TO unavailable_dead_letter`); err != nil {
					t.Fatalf("rename table: %v", err)
				}
			} else {
				// For the delivery update error we leave the dead-letter lookup
				// intact and fail only the delivery state update.
				if tt.table == "event_delivery" {
					if _, err := st.Exec(t.Context(),
						`CREATE FUNCTION fail_delivery_update() RETURNS trigger
						 LANGUAGE plpgsql AS $$ BEGIN
						   IF OLD.state = 'dead_lettered' THEN
						     RAISE EXCEPTION 'forced delivery update failure';
						   END IF;
						   RETURN NEW;
						 END; $$`); err != nil {
						t.Fatalf("create trigger function: %v", err)
					}
					if _, err := st.Exec(t.Context(),
						`CREATE TRIGGER fail_delivery_update BEFORE UPDATE ON event_delivery
						 FOR EACH ROW EXECUTE FUNCTION fail_delivery_update()`); err != nil {
						t.Fatalf("create trigger: %v", err)
					}
				} else {
					createFailTrigger(t, st, tt.table, tt.timing, "fail_requeue")
				}
			}
			if _, err := dispatcher.RequeueDeadLetter(t.Context(), "local", event.ID); err == nil ||
				!strings.Contains(err.Error(), tt.wantMsg) {
				t.Fatalf("RequeueDeadLetter error = %v, want %q", err, tt.wantMsg)
			}
		})
	}
}

func TestReceiverInsertErrors(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name    string
		table   string
		wantMsg string
	}{
		{name: "dedup insert error", table: "delivery_receiver_dedup", wantMsg: "record receiver dedup"},
		{name: "applied insert error", table: "receiver_applied_change", wantMsg: "record receiver applied change"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			st := storetest.New(t)
			c := newTestClock(testInstant)
			event := commitEvent(t, st, transition("receiver-error-subject", "application_submitted", "draft", "submitted"))
			if _, err := st.Exec(t.Context(),
				`ALTER TABLE `+tt.table+` RENAME TO unavailable_`+tt.table); err != nil {
				t.Fatalf("rename %s: %v", tt.table, err)
			}
			err := NewLocalReceiver(st, c).Receive(t.Context(), "local", event)
			if err == nil || !strings.Contains(err.Error(), tt.wantMsg) {
				t.Fatalf("Receive error = %v, want %q", err, tt.wantMsg)
			}
		})
	}
}

func createFailTrigger(t *testing.T, st *store.Store, table, timing, name string) {
	t.Helper()
	createFailTriggerWhen(t, st, table, timing, name, "")
}

func createFailTriggerWhen(t *testing.T, st *store.Store, table, timing, name, condition string) {
	t.Helper()
	function := "raise_" + name
	body := "RAISE EXCEPTION 'forced failure';"
	if condition != "" {
		body = "IF " + condition + " THEN " + body + " END IF; RETURN NEW;"
	}
	if _, err := st.Exec(t.Context(),
		`CREATE FUNCTION `+function+`() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN `+body+` END; $$`); err != nil {
		t.Fatalf("create trigger function %s: %v", function, err)
	}
	if _, err := st.Exec(t.Context(),
		`CREATE TRIGGER `+name+` BEFORE `+timing+` ON `+table+
			` FOR EACH ROW EXECUTE FUNCTION `+function+`()`); err != nil {
		t.Fatalf("create trigger %s: %v", name, err)
	}
}
