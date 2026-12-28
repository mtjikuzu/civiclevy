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
	st := storetest.NewRegistryAdmin(t)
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
	st := storetest.NewRegistryAdmin(t)
	c := newTestClock(testInstant)
	dispatcher := NewDispatcher(st, c, testConfig(), testRegistry(t, map[string]Sender{"local": SenderFunc(
		func(context.Context, string, outbox.Event) error { return nil })}))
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
	st := storetest.NewRegistryAdmin(t)
	c := newTestClock(testInstant)
	event := commitEvent(t, st, transition("decode-subject", "application_submitted", "draft", "submitted"))
	if _, err := st.Exec(t.Context(),
		`UPDATE domain_events_outbox SET envelope = '123'::jsonb WHERE event_id = $1`, event.ID); err != nil {
		t.Fatalf("corrupt envelope: %v", err)
	}
	dispatcher := NewDispatcher(st, c, testConfig(), testRegistry(t, map[string]Sender{"local": SenderFunc(
		func(context.Context, string, outbox.Event) error { return nil })}))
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
			st := storetest.NewRegistryAdmin(t)
			c := newTestClock(testInstant)
			commitEvent(t, st, transition("attempt-error-subject", "application_submitted", "draft", "submitted"))
			createFailTrigger(t, st, "event_delivery_attempt", "INSERT", "fail_attempt_insert")
			dispatcher := NewDispatcher(st, c, testConfig(), testRegistry(t, map[string]Sender{"local": SenderFunc(
				func(context.Context, string, outbox.Event) error {
					if tt.sendFail {
						return errors.New("send failed")
					}
					return nil
				})}))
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
			runLeaseLostCase(t, tt.maxAttempts, tt.sendFail)
		})
	}
}

func runLeaseLostCase(t *testing.T, maxAttempts int, sendFail bool) {
	t.Helper()
	st := storetest.NewRegistryAdmin(t)
	c := newTestClock(testInstant)
	event := commitEvent(t, st, transition("lease-lost-subject", "application_submitted", "draft", "submitted"))
	cfg := testConfig()
	cfg.MaxAttempts = maxAttempts
	sender := SenderFunc(func(ctx context.Context, destination string, ev outbox.Event) error {
		return stealLeaseAndSend(ctx, st, destination, ev.ID, sendFail)
	})
	dispatcher := NewDispatcher(st, c, cfg, testRegistry(t, map[string]Sender{"local": sender}))
	result, err := dispatcher.DispatchDue(t.Context())
	requireNoError(t, "DispatchDue", err)
	requireEqual(t, "lease-lost acknowledged", result.Acknowledged, 0)
	requireEqual(t, "lease-lost failed", result.Failed, 0)
	requireEqual(t, "lease-lost dead lettered", result.DeadLettered, 0)
	record, found, err := dispatcher.Delivery(t.Context(), "local", event.ID)
	requireNoError(t, "lease-lost delivery lookup", err)
	requireTrue(t, "lease-lost delivery found", found)
	requireEqual(t, "lease token", record.LeaseToken, "other-token")
}

func stealLeaseAndSend(ctx context.Context, st *store.Store, destination, eventID string, sendFail bool) error {
	if _, err := st.Exec(ctx,
		`UPDATE event_delivery SET lease_owner = 'other-owner', lease_token = 'other-token'
		 WHERE destination = $1 AND event_id = $2`, destination, eventID); err != nil {
		return err
	}
	if sendFail {
		return errors.New("send failed")
	}
	return nil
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
			st := storetest.NewRegistryAdmin(t)
			c := newTestClock(testInstant)
			commitEvent(t, st, transition("write-error-subject", "application_submitted", "draft", "submitted"))
			createFailTriggerWhen(t, st, tt.table, tt.timing, "fail_write", tt.condition)
			cfg := testConfig()
			cfg.MaxAttempts = tt.maxAttempts
			dispatcher := NewDispatcher(st, c, cfg, testRegistry(t, map[string]Sender{"local": SenderFunc(
				func(context.Context, string, outbox.Event) error {
					return errors.New("send failed")
				})}))
			if _, err := dispatcher.DispatchDue(t.Context()); err == nil {
				t.Fatalf("DispatchDue with failing %s = nil, want error", tt.table)
			}
		})
	}
}

type requeueErrorCase struct {
	name    string
	table   string
	timing  string
	wantMsg string
}

func TestRequeueDeadLetterInternalErrors(t *testing.T) {
	t.Parallel()
	for _, tt := range []requeueErrorCase{
		{name: "lookup error", table: "event_dead_letter", timing: "", wantMsg: "load unresolved dead letter"},
		{name: "resolve error", table: "event_dead_letter", timing: "UPDATE", wantMsg: "resolve dead letter"},
		{name: "delivery update error", table: "event_delivery", timing: "UPDATE", wantMsg: "requeue dead-lettered delivery"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			runRequeueErrorCase(t, tt)
		})
	}
}

func runRequeueErrorCase(t *testing.T, tt requeueErrorCase) {
	t.Helper()
	st := storetest.NewRegistryAdmin(t)
	c := newTestClock(testInstant)
	event := commitEvent(t, st, transition("requeue-error-subject", "application_submitted", "draft", "submitted"))
	cfg := testConfig()
	cfg.MaxAttempts = 1
	dispatcher := NewDispatcher(st, c, cfg, testRegistry(t, map[string]Sender{"local": SenderFunc(
		func(context.Context, string, outbox.Event) error { return errors.New("fail") })}))
	_, err := dispatcher.DispatchDue(t.Context())
	requireNoError(t, "DispatchDue", err)
	installRequeueFailure(t, st, tt.table, tt.timing)
	_, err = dispatcher.RequeueDeadLetter(t.Context(), "local", event.ID)
	requireErrorContains(t, "RequeueDeadLetter", err, tt.wantMsg)
}

func installRequeueFailure(t *testing.T, st *store.Store, table, timing string) {
	t.Helper()
	if timing == "" {
		_, err := st.Exec(t.Context(), `ALTER TABLE event_dead_letter RENAME TO unavailable_dead_letter`)
		requireNoError(t, "rename dead letter table", err)
		return
	}
	if table == "event_delivery" {
		installDeliveryUpdateFailure(t, st)
		return
	}
	createFailTrigger(t, st, table, timing, "fail_requeue")
}

func installDeliveryUpdateFailure(t *testing.T, st *store.Store) {
	t.Helper()
	_, err := st.Exec(t.Context(),
		`CREATE FUNCTION fail_delivery_update() RETURNS trigger
		 LANGUAGE plpgsql AS $$ BEGIN
		   IF OLD.state = 'dead_lettered' THEN
		     RAISE EXCEPTION 'forced delivery update failure';
		   END IF;
		   RETURN NEW;
		 END; $$`)
	requireNoError(t, "create trigger function", err)
	_, err = st.Exec(t.Context(),
		`CREATE TRIGGER fail_delivery_update BEFORE UPDATE ON event_delivery
		 FOR EACH ROW EXECUTE FUNCTION fail_delivery_update()`)
	requireNoError(t, "create trigger", err)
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
			st := storetest.NewRegistryAdmin(t)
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
