package wiring

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type filingTestPayload struct {
	Message string `json:"message"`
}

func (filingTestPayload) Schema() domain.PayloadSchema {
	return domain.VersionOne("FilingTestPayload")
}

func TestFilingOutboxTransactionCommitAndDelivery(t *testing.T) {
	t.Parallel()
	_, registryStore, filingStore := openModuleStores(t)
	instant := time.Date(2026, 12, 24, 9, 30, 0, 0, time.UTC)
	c := clock.NewFixedClock(instant)

	event, err := filing.NewEvent("filing-evt-1", "test_action", "registration-1",
		1, 1, instant, filingTestPayload{Message: "rolled-back"})
	if err != nil {
		t.Fatalf("NewEvent: %v", err)
	}
	rollback := errors.New("rollback")
	err = filingStore.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := filing.Append(ctx, tx, event); err != nil {
			return err
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatalf("rolled-back Append = %v, want rollback", err)
	}
	assertFilingOutboxCount(t, filingStore, 0)

	registry := delivery.NewRegistry()
	var mu sync.Mutex
	var received []delivery.Event
	if err := registry.Register(delivery.Destination{
		ID: "filing-listener",
		Subscriptions: []delivery.Subscription{
			{Source: filing.SourceName, EventType: "*"},
		},
		Grant: auth.Principal{Fields: []string{"*"}},
		EventSender: delivery.EventSenderFunc(func(_ context.Context, _ string, event delivery.Event) error {
			mu.Lock()
			received = append(received, event)
			mu.Unlock()
			return nil
		}),
	}); err != nil {
		t.Fatalf("register listener: %v", err)
	}
	dispatcher := delivery.NewDispatcher(registryStore, c, delivery.DefaultConfig(), registry,
		delivery.WithSource(delivery.RegistrySource()),
		delivery.WithSource(filingOutboxSource(filingStore)))
	result, err := dispatcher.DispatchDue(t.Context())
	if err != nil {
		t.Fatalf("DispatchDue after rollback: %v", err)
	}
	if result.Acknowledged != 0 || result.Failed != 0 || result.DeadLettered != 0 {
		t.Fatalf("DispatchDue after rollback = %+v, want no deliveries", result)
	}
	mu.Lock()
	if len(received) != 0 {
		t.Fatalf("received after rollback = %d, want 0", len(received))
	}
	mu.Unlock()
	assertFilingOutboxCount(t, filingStore, 0)

	err = filingStore.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := filing.Append(ctx, tx, event)
		return err
	})
	if err != nil {
		t.Fatalf("committed Append: %v", err)
	}
	assertFilingOutboxCount(t, filingStore, 1)
	result, err = dispatcher.DispatchDue(t.Context())
	if err != nil {
		t.Fatalf("DispatchDue after commit: %v", err)
	}
	if result.Acknowledged != 1 || result.Failed != 0 || result.DeadLettered != 0 {
		t.Fatalf("DispatchDue after commit = %+v, want one acknowledgement", result)
	}
	mu.Lock()
	if len(received) != 1 {
		t.Fatalf("received after commit = %d, want 1", len(received))
	}
	got := received[0]
	mu.Unlock()
	if got.ID != event.ID || got.Source != filing.Source || got.Type != event.Type ||
		got.Subject != event.Subject || got.Action != "test_action" {
		t.Fatalf("delivered event = %+v", got)
	}
	if _, err := dispatcher.DispatchDue(t.Context()); err != nil {
		t.Fatalf("second DispatchDue: %v", err)
	}
	record, found, err := dispatcher.Delivery(t.Context(), "filing-listener", event.ID)
	if err != nil || !found || record.State != delivery.StateAcknowledged {
		t.Fatalf("Filing delivery = %+v found=%v err=%v", record, found, err)
	}
	mu.Lock()
	if len(received) != 1 {
		t.Fatalf("received after second poll = %d, want 1", len(received))
	}
	mu.Unlock()
}

func assertFilingOutboxCount(t *testing.T, st *store.Store, want int) {
	t.Helper()
	var got int
	if err := st.QueryRow(t.Context(), `SELECT count(*) FROM filing.outbox`).Scan(&got); err != nil {
		t.Fatalf("count filing.outbox: %v", err)
	}
	if got != want {
		t.Fatalf("filing.outbox rows = %d, want %d", got, want)
	}
}

func TestFilingOutboxSourceDescriptorAndDecoder(t *testing.T) {
	t.Parallel()
	_, _, filingStore := openModuleStores(t)
	instant := time.Date(2026, 12, 24, 9, 30, 0, 0, time.UTC)
	source := filingOutboxSource(filingStore)
	if source.Name != filing.SourceName || source.CloudEventsSource != filing.Source ||
		source.Store != filingStore ||
		source.Tables.Outbox != "filing.outbox" ||
		source.Tables.Deliveries != "filing.event_delivery" ||
		source.Tables.Attempts != "filing.event_delivery_attempt" ||
		source.Tables.DeadLetters != "filing.event_dead_letter" {
		t.Fatalf("Filing outbox source = %+v", source)
	}
	if _, err := source.Decode([]byte(`{`)); err == nil {
		t.Fatal("Decode malformed envelope = nil, want error")
	}
	event, err := filing.NewEvent("filing-evt-source", "test_action", "registration-1",
		1, 1, instant, filingTestPayload{Message: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := source.Decode(raw)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if decoded.ID != event.ID || decoded.Source != filing.Source ||
		decoded.Action != "test_action" || decoded.PayloadError != nil {
		t.Fatalf("decoded source event = %+v", decoded)
	}
}

func TestBuildEventDeliveryWithFilingRegistersSecondSource(t *testing.T) {
	t.Parallel()
	_, registryStore, filingStore := openModuleStores(t)
	instant := time.Date(2026, 12, 24, 9, 30, 0, 0, time.UTC)
	dispatcher, err := buildEventDeliveryWithFiling(registryStore, filingStore,
		clock.NewFixedClock(instant), func(string) string { return "" },
		slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("buildEventDeliveryWithFiling: %v", err)
	}
	event, err := filing.NewEvent("filing-evt-wired", "test_action", "registration-1",
		1, 1, instant, filingTestPayload{Message: "wired"})
	if err != nil {
		t.Fatal(err)
	}
	if err := filingStore.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := filing.Append(ctx, tx, event)
		return err
	}); err != nil {
		t.Fatalf("append wired Filing event: %v", err)
	}
	result, err := dispatcher.DispatchDue(t.Context())
	if err != nil {
		t.Fatalf("DispatchDue with both sources: %v", err)
	}
	if result.Acknowledged != 0 || result.Failed != 0 || result.DeadLettered != 0 {
		t.Fatalf("DispatchDue with no Filing subscribers = %+v", result)
	}
}
