package main

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/registration"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestCredentialSignerLoadsPackAndReportsFailure(t *testing.T) {
	t.Parallel()
	instant := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	c := clock.NewFixedClock(instant)
	_, signer, err := deliveryDependencies(c)
	if err != nil || signer == nil || signer.KeyID() == "" {
		t.Fatalf("deliveryDependencies default = %v/%v", signer, err)
	}
	_, signer, err = deliveryDependencies(c, nil)
	if err != nil || signer == nil {
		t.Fatalf("deliveryDependencies nil loader = %v/%v", signer, err)
	}
	_, signer, err = deliveryDependencies(c, func(clock.Clock) (*countrypack.Pack, error) {
		return nil, errors.New("pack unavailable")
	})
	if err == nil || signer != nil || !strings.Contains(err.Error(), "load country pack") {
		t.Fatalf("deliveryDependencies failing loader = %v/%v", signer, err)
	}
}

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

func TestBuildEventDeliveryRoutesRefundClearanceToAccounting(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	instant := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	c := clock.NewFixedClock(instant)
	dispatcher, err := buildEventDelivery(st, c, func(string) string { return "" },
		slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("buildEventDelivery: %v", err)
	}
	event, err := outbox.AppendTaskEvent(t.Context(), st, outbox.TaskEvent{
		SchemaVersion:  outbox.TaskEventSchemaVersion,
		EventType:      outbox.RefundClearanceEventType,
		TaskID:         7,
		Destination:    outbox.TaskDestinationAccounting,
		IdempotencyKey: "task-e4i-refund-wiring",
		OrderingKey:    "case:case-e4i-refund-wiring",
		Payload: outbox.TaskPayload{
			CaseReference:   "case-e4i-refund-wiring",
			Action:          "refund",
			Deadline:        instant.Add(48 * time.Hour),
			TaxType:         "vat",
			RefundReference: "case-e4i-refund-wiring-refund-vat",
		},
		Time: instant,
	})
	if err != nil {
		t.Fatalf("append refund clearance event: %v", err)
	}
	result, err := dispatcher.DispatchDue(t.Context())
	if err != nil || result.Acknowledged != 1 || result.Failed != 0 {
		t.Fatalf("DispatchDue result=%+v err=%v", result, err)
	}
	record, found, err := dispatcher.Delivery(t.Context(),
		outbox.TaskDestinationAccounting, event.ID)
	if err != nil || !found || record.State != delivery.StateAcknowledged {
		t.Fatalf("accounting refund delivery = %+v found=%v err=%v", record, found, err)
	}
	var applied int
	if err := st.QueryRow(t.Context(),
		`SELECT count(*) FROM receiver_applied_change WHERE receiver = $1 AND event_id = $2`,
		outbox.TaskDestinationAccounting, event.ID).Scan(&applied); err != nil {
		t.Fatalf("count applied refund clearance: %v", err)
	}
	if applied != 1 {
		t.Fatalf("accounting applied refund rows = %d, want 1", applied)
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

func TestBuildEventDeliveryRoutesFilingResumptionToProjection(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	instant := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	c := clock.NewFixedClock(instant)
	dispatcher, err := buildEventDelivery(st, c, func(string) string { return "" },
		slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("buildEventDelivery: %v", err)
	}
	event, err := outbox.AppendFilingResumption(t.Context(), st, outbox.ReinstatementNotice{
		Registration:     "typereg-e3i-wiring",
		Taxpayer:         "taxpayer-e3i-wiring",
		TaxType:          "vat",
		RequestReference: "typeregstat-e3i-wiring",
		Owner:            "principal-owner",
		EffectiveDate:    "2026-07-01",
		Reason:           "verified",
		Actor:            "principal-checker-a",
		Office:           "A",
		RequestID:        "req-e3i-wiring",
		Revision:         2,
		Time:             instant,
	})
	if err != nil {
		t.Fatalf("append filing resumption event: %v", err)
	}
	result, err := dispatcher.DispatchDue(t.Context())
	if err != nil || result.Acknowledged != 2 || result.Failed != 0 {
		t.Fatalf("DispatchDue result=%+v err=%v", result, err)
	}
	record, found, err := dispatcher.Delivery(t.Context(), outbox.TaskDestinationFiling, event.ID)
	if err != nil || !found || record.State != delivery.StateAcknowledged {
		t.Fatalf("Filing delivery = %+v found=%v err=%v", record, found, err)
	}
	var count int
	if err := st.QueryRow(t.Context(),
		`SELECT count(*) FROM filing_schedule_projection
		 WHERE tax_type = 'vat' AND period = '2026-07' AND event_id = $1
		   AND registration = 'typereg-e3i-wiring'`,
		event.ID).Scan(&count); err != nil {
		t.Fatalf("count filing schedule projection entries: %v", err)
	}
	if count != 1 {
		t.Fatalf("filing schedule projection entries = %d, want 1", count)
	}
}

func TestBuildEventDeliveryRoutesYearEndChangeToFilingConsumer(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	instant := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	c := clock.NewFixedClock(instant)
	dispatcher, err := buildEventDelivery(st, c, func(string) string { return "" },
		slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("buildEventDelivery: %v", err)
	}
	event, err := outbox.AppendYearEndChange(t.Context(), st, outbox.YearEndChangeNotice{
		Amendment:        "app-e2j-wiring",
		Party:            "party-e2j-wiring",
		Taxpayer:         "taxpayer-e2j-wiring",
		PreviousYearEnd:  "02-28",
		NewYearEnd:       "12-31",
		TaxpayerRevision: 2,
		Time:             instant,
	})
	if err != nil {
		t.Fatalf("append year end event: %v", err)
	}
	result, err := dispatcher.DispatchDue(t.Context())
	if err != nil || result.Acknowledged != 2 || result.Failed != 0 {
		t.Fatalf("DispatchDue result=%+v err=%v", result, err)
	}
	record, found, err := dispatcher.Delivery(t.Context(), outbox.TaskDestinationFiling, event.ID)
	if err != nil || !found || record.State != delivery.StateAcknowledged {
		t.Fatalf("Filing delivery = %+v found=%v err=%v", record, found, err)
	}
	var count int
	if err := st.QueryRow(t.Context(),
		`SELECT count(*) FROM year_end_filing_instruction
		 WHERE event_id = $1 AND previous_year_end = '02-28' AND new_year_end = '12-31'
		   AND taxpayer_revision = 2`,
		event.ID).Scan(&count); err != nil {
		t.Fatalf("count Filing instructions: %v", err)
	}
	if count != 1 {
		t.Fatalf("Filing instructions = %d, want 1", count)
	}

	taskEvent, err := outbox.AppendTaskEvent(t.Context(), st, outbox.TaskEvent{
		SchemaVersion:  outbox.TaskEventSchemaVersion,
		TaskID:         2,
		Destination:    outbox.TaskDestinationFiling,
		IdempotencyKey: "task-e2j-wiring",
		OrderingKey:    "case:e2j-wiring",
		Payload: outbox.TaskPayload{
			CaseReference: "case-e2j-wiring",
			Action:        "filing_task",
			Deadline:      instant.Add(48 * time.Hour),
		},
		Time: instant,
	})
	if err != nil {
		t.Fatalf("append filing task event: %v", err)
	}
	result, err = dispatcher.DispatchDue(t.Context())
	if err != nil || result.Acknowledged != 1 || result.Failed != 0 {
		t.Fatalf("task DispatchDue result=%+v err=%v", result, err)
	}
	record, found, err = dispatcher.Delivery(t.Context(), outbox.TaskDestinationFiling, taskEvent.ID)
	if err != nil || !found || record.State != delivery.StateAcknowledged {
		t.Fatalf("Filing task delivery = %+v found=%v err=%v", record, found, err)
	}
}

func TestDispatcherRoutesRejectionToOwnerNotices(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := storetest.New(t)
	instant := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	dispatcher, err := buildEventDelivery(st, clock.NewFixedClock(instant), func(string) string { return "" }, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.Exec(ctx, `WITH app AS (
 INSERT INTO party_application (reference,kind,purpose,state,source,maker,office,pack_version,revision,created_at,updated_at,lineage)
 VALUES ('app-e1f','individual','full','rejected','assisted','maker','A','EXAMPLE-1',1,$1,$1,'app-e1f') RETURNING reference)
 INSERT INTO party_application_version(application,revision,recorded_at,profile)
 SELECT reference,1,$1,'{"contact":{"email":"owner@example.test"}}' FROM app`, instant)
	if err != nil {
		t.Fatal(err)
	}
	event, err := outbox.AppendTransition(ctx, st, outbox.Transition{
		Subject: "app-e1f", Revision: 1, Action: registration.ActionRejected, PreviousState: "submitted", NextState: "rejected", Time: instant,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dispatcher.DispatchDue(ctx); err != nil {
		t.Fatal(err)
	}
	var recipient string
	err = st.QueryRow(ctx, `SELECT n.recipient FROM owner_notice n JOIN event_delivery d USING(event_id)
 WHERE d.destination=$1 AND d.state='acknowledged' AND n.event_id=$2`, registration.NoticeDestination, event.ID).Scan(&recipient)
	if err != nil || recipient != "owner@example.test" {
		t.Fatalf("delivered to %q: %v", recipient, err)
	}
}
