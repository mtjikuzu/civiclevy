package main

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestBuildEventDeliveryRoutesTaskEventToSubscribedDestinationOnly(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	instant := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	c := clock.NewFixedClock(instant)
	dispatcher, err := buildEventDelivery(st, c, func(string) string { return "" },
		slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("buildEventDelivery: %v", err)
	}
	var event outbox.Event
	err = st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var appendErr error
		event, appendErr = outbox.AppendTaskEvent(ctx, tx, outbox.TaskEvent{
			SchemaVersion:  outbox.TaskEventSchemaVersion,
			TaskID:         1,
			Destination:    outbox.TaskDestinationAccounting,
			IdempotencyKey: "task-e1e-wiring",
			OrderingKey:    "case:e1e-wiring",
			Payload: outbox.TaskPayload{
				CaseReference: "case-e1e-wiring",
				Action:        "refund",
				Deadline:      instant.Add(48 * time.Hour),
			},
			Time: instant,
		})
		return appendErr
	})
	if err != nil {
		t.Fatalf("append task event: %v", err)
	}
	result, err := dispatcher.DispatchDue(t.Context())
	if err != nil || result.Acknowledged != 1 || result.Failed != 0 {
		t.Fatalf("DispatchDue result=%+v err=%v", result, err)
	}
	record, found, err := dispatcher.Delivery(t.Context(), outbox.TaskDestinationAccounting, event.ID)
	if err != nil || !found || record.State != delivery.StateAcknowledged {
		t.Fatalf("accounting delivery = %+v found=%v err=%v", record, found, err)
	}
	if _, found, err := dispatcher.Delivery(t.Context(), LocalDeliveryDestination, event.ID); err != nil || found {
		t.Fatalf("local destination delivery found=%v err=%v, want none", found, err)
	}
	var applied int
	if err := st.QueryRow(t.Context(),
		`SELECT count(*) FROM receiver_applied_change WHERE receiver = $1 AND event_id = $2`,
		outbox.TaskDestinationAccounting, event.ID).Scan(&applied); err != nil {
		t.Fatalf("count applied change: %v", err)
	}
	if applied != 1 {
		t.Fatalf("accounting applied rows = %d, want 1", applied)
	}
}

func TestBuildEventDeliveryWiresLocalReceiver(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	instant := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	c := clock.NewFixedClock(instant)
	values := map[string]string{
		"CIVICLEVY_DELIVERY_MAX_ATTEMPTS":   "4",
		"CIVICLEVY_DELIVERY_RETRY_BASE":     "2s",
		"CIVICLEVY_DELIVERY_RETRY_MAX":      "10s",
		"CIVICLEVY_DELIVERY_LEASE_DURATION": "3s",
		"CIVICLEVY_DELIVERY_POLL_INTERVAL":  "4s",
	}
	dispatcher, err := buildEventDelivery(st, c, func(key string) string { return values[key] },
		slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("buildEventDelivery: %v", err)
	}
	var event outbox.Event
	err = st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var appendErr error
		event, appendErr = outbox.AppendTransition(ctx, tx, outbox.Transition{
			Subject:       "wired-subject",
			TargetKind:    "registration-application",
			Revision:      1,
			Action:        "application_submitted",
			PreviousState: "draft",
			NextState:     "submitted",
			ChangedFields: []string{"state"},
			Time:          instant,
		})
		return appendErr
	})
	if err != nil {
		t.Fatalf("append outbox event: %v", err)
	}
	result, err := dispatcher.DispatchDue(t.Context())
	if err != nil || result.Acknowledged != 1 {
		t.Fatalf("wired DispatchDue result=%+v err=%v", result, err)
	}
	var receiver, appliedID string
	err = st.QueryRow(t.Context(),
		`SELECT receiver, event_id FROM receiver_applied_change WHERE event_id = $1`, event.ID).
		Scan(&receiver, &appliedID)
	if err != nil {
		t.Fatalf("query applied change: %v", err)
	}
	if receiver != LocalDeliveryDestination || appliedID != event.ID {
		t.Fatalf("applied change = %q/%q", receiver, appliedID)
	}

	bad, err := buildEventDelivery(st, c, func(key string) string {
		if key == "CIVICLEVY_DELIVERY_MAX_ATTEMPTS" {
			return "0"
		}
		return ""
	}, slog.New(slog.DiscardHandler))
	if err == nil || bad != nil || !strings.Contains(err.Error(), "configure event delivery") {
		t.Fatalf("invalid config result=%v err=%v", bad, err)
	}

	startEventDelivery(t.Context(), nil)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	nilDispatcher := delivery.NewDispatcher(nil, c, delivery.DefaultConfig(), nil)
	startEventDelivery(ctx, nilDispatcher)
}
