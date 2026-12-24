package wiring

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/simulated/accounting"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	wiringHandoffReference = "HND-000001"
	wiringPostReference    = "RET-000001/v1/post/1"
	wiringReturnReference  = "RET-000001"
	wiringCurrency         = "example"
	wiringAmount           = "42500.00"
	wiringRegistration     = "CLREG-0000000000000001"
	wiringTaxpayer         = "TP-000001"
)

type accountingMutableClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *accountingMutableClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *accountingMutableClock) Set(at time.Time) {
	c.mu.Lock()
	c.at = at
	c.mu.Unlock()
}

func openAccountingModuleStores(t *testing.T) (string, *store.Store, *store.Store, *store.Store) {
	t.Helper()
	base, registry, filingStore := openModuleStores(t)
	accountingStore, err := OpenAccountingStore(t.Context(), base)
	if err != nil {
		t.Fatalf("open Accounting store: %v", err)
	}
	t.Cleanup(accountingStore.Close)
	if err := accountingStore.Init(t.Context()); err != nil {
		t.Fatalf("apply Accounting migrations: %v", err)
	}
	return base, registry, filingStore, accountingStore
}

func newAccountingDispatcher(t *testing.T, dir string, c clock.Clock) (*store.Store, *store.Store, *store.Store, *delivery.Dispatcher) {
	t.Helper()
	_, registryStore, filingStore, accountingStore := openAccountingModuleStores(t)
	env := map[string]string{"CIVICLEVY_ACCOUNTING_DIR": dir}
	dispatcher, err := buildEventDeliveryWithModules(registryStore,
		deliveryModuleStores{filing: filingStore, accounting: accountingStore},
		c, func(key string) string { return env[key] }, slog.New(slog.DiscardHandler), nil)
	if err != nil {
		t.Fatalf("build event delivery: %v", err)
	}
	return registryStore, filingStore, accountingStore, dispatcher
}

func writeAccountingFixture(t *testing.T, dir, name string, data []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
		t.Fatalf("write fixture %s: %v", name, err)
	}
}

func accountingHandoffRequest(t *testing.T) filing.HandoffRequestInput {
	t.Helper()
	return filing.HandoffRequestInput{
		HandoffReference:      wiringHandoffReference,
		RegistrationReference: wiringRegistration,
		TaxpayerReference:     wiringTaxpayer,
		TaxType:               "vat",
		ReturnReference:       wiringReturnReference,
		ReturnType:            "vat_return",
		PeriodStart:           "2026-12-01",
		PeriodEnd:             "2027-01-01",
		Cause:                 filing.HandoffCauseFirstPosting,
		Entries: []filing.HandoffEntryInput{{
			Kind:      filing.HandoffEntryPost,
			VersionNo: 1,
			Sequence:  1,
			Amount:    wiringAmount,
			Currency:  wiringCurrency,
		}},
		DueDate:          "2027-01-20",
		StatutoryDueDate: "2027-01-20",
		FiledAt:          time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC),
		FiledOn:          "2027-01-05",
		FirstFiledOn:     "2027-01-05",
	}
}

func appendAccountingHandoffEvent(t *testing.T, filingStore *store.Store, id string, sequence int, at time.Time) filing.OutboxEvent {
	t.Helper()
	payload, err := filing.BuildLiabilityHandoffRequested(accountingHandoffRequest(t))
	if err != nil {
		t.Fatalf("build handoff: %v", err)
	}
	event, err := filing.NewEvent(id, filing.ActionLiabilityHandoffRequested,
		payload.RegistrationReference, 1, sequence, at, payload)
	if err != nil {
		t.Fatalf("build handoff event: %v", err)
	}
	if err := filingStore.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, appendErr := filing.Append(ctx, tx, event)
		return appendErr
	}); err != nil {
		t.Fatalf("append handoff event: %v", err)
	}
	return event
}

func accountingJournalCount(t *testing.T, st *store.Store) int {
	t.Helper()
	var count int
	if err := st.QueryRow(t.Context(), `SELECT count(*) FROM accounting.journal`).Scan(&count); err != nil {
		t.Fatalf("count accounting journal: %v", err)
	}
	return count
}

func accountingOutboxCount(t *testing.T, st *store.Store, action string) int {
	t.Helper()
	var count int
	if err := st.QueryRow(t.Context(),
		`SELECT count(*) FROM accounting.outbox WHERE event_type = $1`,
		accounting.EventType(action)).Scan(&count); err != nil {
		t.Fatalf("count accounting outbox: %v", err)
	}
	return count
}

func assertAccountingDispatch(t *testing.T, dispatcher *delivery.Dispatcher, acknowledged, failed int) {
	t.Helper()
	result, err := dispatcher.DispatchDue(t.Context())
	if err != nil || result.Acknowledged != acknowledged || result.Failed != failed ||
		result.DeadLettered != 0 {
		t.Fatalf("DispatchDue = %+v, %v; want ack=%d failed=%d dead=0",
			result, err, acknowledged, failed)
	}
}

func assertAccountingDelivery(t *testing.T, dispatcher *delivery.Dispatcher,
	eventID, state string, attempts int, errorText string,
) {
	t.Helper()
	record, found, err := dispatcher.Delivery(t.Context(), accounting.Destination, eventID)
	if err != nil || !found || record.State != state || record.Attempts != attempts {
		t.Fatalf("delivery for %s = %+v found=%v err=%v; want state=%s attempts=%d",
			eventID, record, found, err, state, attempts)
	}
	if errorText != "" && !strings.Contains(record.LastError, errorText) {
		t.Fatalf("delivery last error = %q, want containing %q", record.LastError, errorText)
	}
}

func assertAccountingJournalRows(t *testing.T, st *store.Store, want int) {
	t.Helper()
	if got := accountingJournalCount(t, st); got != want {
		t.Fatalf("journal rows = %d, want %d", got, want)
	}
}

func assertAccountingOutboxRows(t *testing.T, st *store.Store, action string, want int) {
	t.Helper()
	if got := accountingOutboxCount(t, st, action); got != want {
		t.Fatalf("%s events = %d, want %d", action, got, want)
	}
}

func TestAccountingReceiverUnavailableThenRetriedThroughProductionWiring(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeAccountingFixture(t, dir, "unavailable", []byte("1"))
	instant := time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)
	c := &accountingMutableClock{at: instant}
	_, filingStore, accountingStore, dispatcher := newAccountingDispatcher(t, dir, c)
	event := appendAccountingHandoffEvent(t, filingStore, "evt-handoff-wiring-unavailable", 1, instant)

	assertAccountingDispatch(t, dispatcher, 0, 1)
	assertAccountingDelivery(t, dispatcher, event.ID, delivery.StatePending, 1, "accounting unavailable")
	assertAccountingJournalRows(t, accountingStore, 0)
	assertAccountingOutboxRows(t, accountingStore, accounting.ActionLiabilityHandoffAcknowledged, 0)

	if err := os.Remove(filepath.Join(dir, "unavailable")); err != nil {
		t.Fatalf("remove unavailable fixture: %v", err)
	}
	c.Set(instant.Add(2 * time.Minute))
	assertAccountingDispatch(t, dispatcher, 1, 0)
	assertAccountingDelivery(t, dispatcher, event.ID, delivery.StateAcknowledged, 2, "")
	assertAccountingJournalRows(t, accountingStore, 1)
	assertAccountingOutboxRows(t, accountingStore, accounting.ActionLiabilityHandoffAcknowledged, 1)
	assertAccountingDispatch(t, dispatcher, 0, 0)
	assertAccountingJournalRows(t, accountingStore, 1)
	assertAccountingSourceDescriptor(t, accountingStore)
}

func assertAccountingSourceDescriptor(t *testing.T, accountingStore *store.Store) {
	t.Helper()
	source := accountingOutboxSource(accountingStore)
	if source.Name != accounting.SourceName || source.CloudEventsSource != accounting.Source ||
		source.Store != accountingStore ||
		source.Tables.Outbox != "accounting.outbox" ||
		source.Tables.Deliveries != "accounting.event_delivery" ||
		source.Tables.Attempts != "accounting.event_delivery_attempt" ||
		source.Tables.DeadLetters != "accounting.event_dead_letter" {
		t.Fatalf("accounting outbox source = %+v", source)
	}
	if _, err := source.Decode([]byte(`{`)); err == nil {
		t.Fatal("Decode malformed accounting envelope = nil, want error")
	}
	assertAccountingAckEnvelope(t, accountingStore, source)
}

func assertAccountingAckEnvelope(t *testing.T, accountingStore *store.Store, source delivery.Source) {
	t.Helper()
	var envelope []byte
	if err := accountingStore.QueryRow(t.Context(),
		`SELECT envelope FROM accounting.outbox LIMIT 1`).Scan(&envelope); err != nil {
		t.Fatalf("read accounting envelope: %v", err)
	}
	decoded, err := source.Decode(envelope)
	if err != nil {
		t.Fatalf("Decode accounting envelope: %v", err)
	}
	if decoded.ID == "" || decoded.Source != accounting.Source ||
		decoded.Action != accounting.ActionLiabilityHandoffAcknowledged || decoded.PayloadError != nil {
		t.Fatalf("decoded accounting event = %+v", decoded)
	}
}

func TestAccountingFixtureRefusalAndRegistryTaskRoutingThroughWiring(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeAccountingFixture(t, dir, "refuse.json",
		[]byte(`{"`+wiringPostReference+`":"account_closed"}`))
	instant := time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)
	c := clock.NewFixedClock(instant)
	registryStore, filingStore, accountingStore, dispatcher := newAccountingDispatcher(t, dir, c)
	handoff := appendAccountingHandoffEvent(t, filingStore, "evt-handoff-wiring-refused", 1, instant)

	assertFixtureRefusal(t, dispatcher, accountingStore, handoff.ID)
	if err := os.Remove(filepath.Join(dir, "refuse.json")); err != nil {
		t.Fatalf("remove refuse fixture: %v", err)
	}
	appendAccountingHandoffEvent(t, filingStore, "evt-handoff-wiring-retried", 2, instant)
	assertAcceptedAfterFixtureRemoval(t, dispatcher, accountingStore)
	assertRegistryTaskStillRouted(t, registryStore, accountingStore, dispatcher, instant)
}

func assertFixtureRefusal(t *testing.T, dispatcher *delivery.Dispatcher, accountingStore *store.Store, handoffID string) {
	t.Helper()
	assertAccountingDispatch(t, dispatcher, 1, 0)
	assertAccountingJournalRows(t, accountingStore, 0)
	assertAccountingOutboxRows(t, accountingStore, accounting.ActionLiabilityHandoffRefused, 1)
	assertAccountingDelivery(t, dispatcher, handoffID, delivery.StateAcknowledged, 1, "")
	var refusalData []byte
	if err := accountingStore.QueryRow(t.Context(),
		`SELECT data FROM accounting.outbox WHERE event_type = $1`,
		accounting.EventType(accounting.ActionLiabilityHandoffRefused)).Scan(&refusalData); err != nil {
		t.Fatalf("read refusal payload: %v", err)
	}
	var refusal accounting.LiabilityHandoffRefused
	if err := json.Unmarshal(refusalData, &refusal); err != nil {
		t.Fatalf("decode refusal payload: %v", err)
	}
	if refusal.HandoffReference != wiringHandoffReference || refusal.Reason != "account_closed" {
		t.Fatalf("refusal payload = %+v", refusal)
	}
}

func assertAcceptedAfterFixtureRemoval(t *testing.T, dispatcher *delivery.Dispatcher, accountingStore *store.Store) {
	t.Helper()
	assertAccountingDispatch(t, dispatcher, 1, 0)
	assertAccountingJournalRows(t, accountingStore, 1)
	assertAccountingOutboxRows(t, accountingStore, accounting.ActionLiabilityHandoffAcknowledged, 1)
}

func assertRegistryTaskStillRouted(t *testing.T, registryStore, accountingStore *store.Store,
	dispatcher *delivery.Dispatcher, instant time.Time,
) {
	t.Helper()
	taskEvent := appendAccountingTaskEvent(t, registryStore, instant)
	assertAccountingDispatch(t, dispatcher, 1, 0)
	var applied int
	if err := registryStore.QueryRow(t.Context(),
		`SELECT count(*) FROM receiver_applied_change WHERE receiver = $1 AND event_id = $2`,
		outbox.TaskDestinationAccounting, taskEvent.ID).Scan(&applied); err != nil {
		t.Fatalf("count task applied rows: %v", err)
	}
	if applied != 1 {
		t.Fatalf("task applied rows = %d, want 1", applied)
	}
	assertAccountingJournalRows(t, accountingStore, 1)
}

func appendAccountingTaskEvent(t *testing.T, registryStore *store.Store, instant time.Time) outbox.Event {
	t.Helper()
	var taskEvent outbox.Event
	err := registryStore.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var appendErr error
		taskEvent, appendErr = outbox.AppendTaskEvent(ctx, tx, outbox.TaskEvent{
			SchemaVersion:  outbox.TaskEventSchemaVersion,
			TaskID:         11,
			Destination:    outbox.TaskDestinationAccounting,
			IdempotencyKey: "task-accounting-wiring",
			OrderingKey:    "case:accounting-wiring",
			Payload: outbox.TaskPayload{
				CaseReference: "case-accounting-wiring",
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
	return taskEvent
}

func TestOpenAccountingStoreSessionAndBoundary(t *testing.T) {
	t.Parallel()
	base, _, filingStore, accountingStore := openAccountingModuleStores(t)
	var currentUser, schema, path string
	if err := accountingStore.QueryRow(t.Context(),
		`SELECT current_user, current_schema(), current_setting('search_path')`,
	).Scan(&currentUser, &schema, &path); err != nil {
		t.Fatalf("Accounting session identity: %v", err)
	}
	if currentUser != accounting.RuntimeRole || schema != accounting.Schema || path != "accounting, core" {
		t.Fatalf("Accounting session = %s/%s/%s", currentUser, schema, path)
	}
	var count int
	if err := accountingStore.QueryRow(t.Context(), `SELECT count(*) FROM accounting.journal`).Scan(&count); err != nil {
		t.Fatalf("Accounting role reads own journal: %v", err)
	}
	err := accountingStore.QueryRow(t.Context(), `SELECT count(*) FROM registry.taxpayer`).Scan(&count)
	if !permissionDenied(err) {
		t.Fatalf("Accounting role reads registry.taxpayer = %v, want permission denied", err)
	}
	err = accountingStore.QueryRow(t.Context(), `SELECT count(*) FROM filing.marker`).Scan(&count)
	if !permissionDenied(err) {
		t.Fatalf("Accounting role reads filing.marker = %v, want permission denied", err)
	}
	err = filingStore.QueryRow(t.Context(), `SELECT count(*) FROM accounting.journal`).Scan(&count)
	if !permissionDenied(err) {
		t.Fatalf("Filing role reads accounting.journal = %v, want permission denied", err)
	}
	admin := connectURL(t, base)
	if owner := queryString(t, admin, `SELECT pg_get_userbyid(nspowner) FROM pg_namespace WHERE nspname = 'accounting'`); owner != "civiclevy_owner" {
		t.Fatalf("accounting schema owner = %q, want civiclevy_owner", owner)
	}
	if queryBool(t, admin, `SELECT has_schema_privilege('civiclevy_filing_runtime', 'accounting', 'USAGE')`) {
		t.Fatal("Filing role has USAGE on accounting")
	}
	if queryBool(t, admin, `SELECT has_schema_privilege('civiclevy_accounting_runtime', 'filing', 'USAGE')`) {
		t.Fatal("Accounting role has USAGE on filing")
	}
}

func queryString(t *testing.T, conn *pgx.Conn, query string, args ...any) string {
	t.Helper()
	var value string
	if err := conn.QueryRow(t.Context(), query, args...).Scan(&value); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return value
}
