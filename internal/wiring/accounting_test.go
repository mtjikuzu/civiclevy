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

const (
	wiringHandoffReference = "HND-000001"
	wiringPostReference    = "RET-000001/v1/post/1"
	wiringReturnReference  = "RET-000001"
	wiringCurrency         = "example"
	wiringAmount           = "42500.00"
	wiringRegistration     = "CLREG-0000000000000001"
	wiringTaxpayer         = "TP-000001"
)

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

func TestAccountingReceiverUnavailableThenRetriedThroughProductionWiring(t *testing.T) {
	t.Parallel()
	_, registryStore, filingStore, accountingStore := openAccountingModuleStores(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "unavailable"), []byte("1"), 0o600); err != nil {
		t.Fatalf("write unavailable fixture: %v", err)
	}
	instant := time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)
	c := &accountingMutableClock{at: instant}
	env := map[string]string{"CIVICLEVY_ACCOUNTING_DIR": dir}
	dispatcher, err := buildEventDeliveryWithModules(registryStore, filingStore, accountingStore,
		c, func(key string) string { return env[key] }, slog.New(slog.DiscardHandler), nil)
	if err != nil {
		t.Fatalf("build event delivery: %v", err)
	}
	event := appendAccountingHandoffEvent(t, filingStore, "evt-handoff-wiring-unavailable", 1, instant)

	result, err := dispatcher.DispatchDue(t.Context())
	if err != nil {
		t.Fatalf("DispatchDue while unavailable: %v", err)
	}
	if result.Failed != 1 || result.Acknowledged != 0 || result.DeadLettered != 0 {
		t.Fatalf("DispatchDue while unavailable = %+v, want one failed attempt", result)
	}
	record, found, err := dispatcher.Delivery(t.Context(), accounting.Destination, event.ID)
	if err != nil || !found || record.State != delivery.StatePending || record.Attempts != 1 {
		t.Fatalf("delivery while unavailable = %+v found=%v err=%v", record, found, err)
	}
	if !strings.Contains(record.LastError, "accounting unavailable") {
		t.Fatalf("delivery last error = %q, want accounting unavailable", record.LastError)
	}
	if got := accountingJournalCount(t, accountingStore); got != 0 {
		t.Fatalf("journal rows while unavailable = %d, want 0", got)
	}
	if got := accountingOutboxCount(t, accountingStore, accounting.ActionLiabilityHandoffAcknowledged); got != 0 {
		t.Fatalf("acknowledgement events while unavailable = %d, want 0", got)
	}

	if err := os.Remove(filepath.Join(dir, "unavailable")); err != nil {
		t.Fatalf("remove unavailable fixture: %v", err)
	}
	c.Set(instant.Add(2 * time.Minute))
	result, err = dispatcher.DispatchDue(t.Context())
	if err != nil {
		t.Fatalf("DispatchDue after recovery: %v", err)
	}
	if result.Acknowledged != 1 || result.Failed != 0 || result.DeadLettered != 0 {
		t.Fatalf("DispatchDue after recovery = %+v, want one acknowledgement", result)
	}
	record, found, err = dispatcher.Delivery(t.Context(), accounting.Destination, event.ID)
	if err != nil || !found || record.State != delivery.StateAcknowledged || record.Attempts != 2 {
		t.Fatalf("delivery after recovery = %+v found=%v err=%v", record, found, err)
	}
	if got := accountingJournalCount(t, accountingStore); got != 1 {
		t.Fatalf("journal rows after recovery = %d, want 1", got)
	}
	if got := accountingOutboxCount(t, accountingStore, accounting.ActionLiabilityHandoffAcknowledged); got != 1 {
		t.Fatalf("acknowledgement events after recovery = %d, want 1", got)
	}
	if _, err := dispatcher.DispatchDue(t.Context()); err != nil {
		t.Fatalf("second DispatchDue after recovery: %v", err)
	}
	if got := accountingJournalCount(t, accountingStore); got != 1 {
		t.Fatalf("journal rows after repeat poll = %d, want 1", got)
	}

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
	_, registryStore, filingStore, accountingStore := openAccountingModuleStores(t)
	dir := t.TempDir()
	refuse := `{"` + wiringPostReference + `":"account_closed"}`
	if err := os.WriteFile(filepath.Join(dir, "refuse.json"), []byte(refuse), 0o600); err != nil {
		t.Fatalf("write refuse fixture: %v", err)
	}
	instant := time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)
	c := clock.NewFixedClock(instant)
	env := map[string]string{"CIVICLEVY_ACCOUNTING_DIR": dir}
	dispatcher, err := buildEventDeliveryWithModules(registryStore, filingStore, accountingStore,
		c, func(key string) string { return env[key] }, slog.New(slog.DiscardHandler), nil)
	if err != nil {
		t.Fatalf("build event delivery: %v", err)
	}
	handoff := appendAccountingHandoffEvent(t, filingStore, "evt-handoff-wiring-refused", 1, instant)
	result, err := dispatcher.DispatchDue(t.Context())
	if err != nil || result.Acknowledged != 1 || result.Failed != 0 {
		t.Fatalf("DispatchDue refused handoff = %+v, %v", result, err)
	}
	if got := accountingJournalCount(t, accountingStore); got != 0 {
		t.Fatalf("journal rows after refusal = %d, want 0", got)
	}
	if got := accountingOutboxCount(t, accountingStore, accounting.ActionLiabilityHandoffRefused); got != 1 {
		t.Fatalf("refusal events = %d, want 1", got)
	}
	record, found, err := dispatcher.Delivery(t.Context(), accounting.Destination, handoff.ID)
	if err != nil || !found || record.State != delivery.StateAcknowledged {
		t.Fatalf("refusal delivery = %+v found=%v err=%v", record, found, err)
	}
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

	if err := os.Remove(filepath.Join(dir, "refuse.json")); err != nil {
		t.Fatalf("remove refuse fixture: %v", err)
	}
	appendAccountingHandoffEvent(t, filingStore, "evt-handoff-wiring-retried", 2, instant)
	result, err = dispatcher.DispatchDue(t.Context())
	if err != nil || result.Acknowledged != 1 || result.Failed != 0 {
		t.Fatalf("DispatchDue retried handoff = %+v, %v", result, err)
	}
	if got := accountingJournalCount(t, accountingStore); got != 1 {
		t.Fatalf("journal rows after retry = %d, want 1", got)
	}
	if got := accountingOutboxCount(t, accountingStore, accounting.ActionLiabilityHandoffAcknowledged); got != 1 {
		t.Fatalf("acknowledgement events after retry = %d, want 1", got)
	}

	var taskEvent outbox.Event
	err = registryStore.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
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
	result, err = dispatcher.DispatchDue(t.Context())
	if err != nil || result.Acknowledged != 1 || result.Failed != 0 {
		t.Fatalf("DispatchDue task event = %+v, %v", result, err)
	}
	var applied int
	if err := registryStore.QueryRow(t.Context(),
		`SELECT count(*) FROM receiver_applied_change WHERE receiver = $1 AND event_id = $2`,
		outbox.TaskDestinationAccounting, taskEvent.ID).Scan(&applied); err != nil {
		t.Fatalf("count task applied rows: %v", err)
	}
	if applied != 1 {
		t.Fatalf("task applied rows = %d, want 1", applied)
	}
	if got := accountingJournalCount(t, accountingStore); got != 1 {
		t.Fatalf("task event changed accounting journal: rows = %d, want 1", got)
	}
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
