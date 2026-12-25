package wiring

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/registration"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

var f2qInstant = time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)

func f2qReturnSubmittedEvent(t *testing.T, id string, nilReturn bool) filing.OutboxEvent {
	t.Helper()
	payload := filing.ReturnSubmittedPayload{
		Return:                "return-wiring",
		Version:               1,
		Kind:                  filing.ReturnKindOriginal,
		Channel:               filing.ReturnChannelAPI,
		FiledAt:               f2qInstant,
		FiledOn:               "2027-01-05",
		Digest:                strings.Repeat("a", 64),
		Nil:                   nilReturn,
		TaxpayerReference:     "taxpayer-f2q",
		RegistrationReference: "typereg-f2q",
	}
	event, err := filing.NewEvent(id, filing.ActionReturnSubmitted, payload.RegistrationReference,
		1, 1, f2qInstant, payload)
	if err != nil {
		t.Fatalf("build return_submitted event: %v", err)
	}
	return event
}

func appendFilingTestEvent(t *testing.T, st *store.Store, event filing.OutboxEvent) {
	t.Helper()
	if err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := filing.Append(ctx, tx, event)
		return err
	}); err != nil {
		t.Fatalf("append return_submitted event: %v", err)
	}
}

func f2qWiringCount(t *testing.T, st *store.Store, query string, args ...any) int64 {
	t.Helper()
	var count int64
	if err := st.QueryRow(t.Context(), query, args...).Scan(&count); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return count
}

func TestF2qReturnSubmittedDeliveredToRegistryActivityOnce(t *testing.T) {
	t.Parallel()
	_, registry, filingStore := openModuleStores(t)
	if _, err := registry.Exec(t.Context(),
		`INSERT INTO taxpayer (reference, party, tin, registered_on, status, created_at)
		 VALUES ('taxpayer-f2q', 'party-f2q', '000000991', '2026-12-15', 'active', $1)`,
		f2qInstant); err != nil {
		t.Fatalf("seed taxpayer: %v", err)
	}
	dispatcher := buildFilingDispatcherWithClock(t, registry, filingStore)
	nonNil := f2qReturnSubmittedEvent(t, "return-submitted:return-wiring:v1", false)
	appendFilingTestEvent(t, filingStore, nonNil)
	result, err := dispatcher.DispatchDue(t.Context())
	if err != nil {
		t.Fatalf("DispatchDue: %v", err)
	}
	if result.Acknowledged != 1 || result.Failed != 0 || result.DeadLettered != 0 {
		t.Fatalf("DispatchDue = %+v, want one acknowledgement", result)
	}
	record, found, err := dispatcher.Delivery(t.Context(),
		registration.FilingActivityDestination, nonNil.ID)
	if err != nil || !found || record.State != delivery.StateAcknowledged {
		t.Fatalf("return_submitted delivery = %+v found=%v err=%v", record, found, err)
	}
	f2qAssertActivityCounts(t, registry, 1, 1)

	if _, err := filingStore.Exec(t.Context(), `
		UPDATE event_delivery
		SET state = 'pending', next_attempt_at = $3,
		    acknowledged_at = NULL, lease_owner = '', lease_token = '',
		    lease_expires_at = NULL, last_error = '', updated_at = $3
		WHERE destination = $1 AND event_id = $2`,
		registration.FilingActivityDestination, nonNil.ID, f2qInstant); err != nil {
		t.Fatalf("reset delivery for redelivery: %v", err)
	}
	redelivered, err := dispatcher.DispatchDue(t.Context())
	if err != nil {
		t.Fatalf("DispatchDue after redelivery: %v", err)
	}
	if redelivered.Acknowledged != 1 || redelivered.Failed != 0 || redelivered.DeadLettered != 0 {
		t.Fatalf("redelivery result = %+v, want one acknowledgement", redelivered)
	}
	f2qAssertActivityCounts(t, registry, 1, 1)

	waived := f2qReturnSubmittedEvent(t, "return-submitted:return-wiring:v2", true)
	waived.Revision = 2
	waived.Sequence = 2
	appendFilingTestEvent(t, filingStore, waived)
	if _, err := dispatcher.DispatchDue(t.Context()); err != nil {
		t.Fatalf("DispatchDue for nil return: %v", err)
	}
	f2qAssertActivityCounts(t, registry, 2, 1)
	if got := f2qWiringCount(t, registry,
		`SELECT count(*) FROM filing_return_activity WHERE event_id = $1 AND NOT counts_as_activity`,
		waived.ID); got != 1 {
		t.Fatalf("waived nil projection rows = %d, want 1", got)
	}
}

func f2qAssertActivityCounts(t *testing.T, registry *store.Store, projection, activity int64) {
	t.Helper()
	if got := f2qWiringCount(t, registry, `SELECT count(*) FROM filing_return_activity`); got != projection {
		t.Fatalf("filing_return_activity rows = %d, want %d", got, projection)
	}
	if got := f2qWiringCount(t, registry,
		`SELECT count(*) FROM taxpayer_activity WHERE kind = $1`, registration.ActivityVATFiling); got != activity {
		t.Fatalf("vat_filing activity rows = %d, want %d", got, activity)
	}
}

func buildFilingDispatcherWithClock(t *testing.T, registry, filingStore *store.Store) *delivery.Dispatcher {
	t.Helper()
	dispatcher, err := buildEventDeliveryWithModules(registry,
		deliveryModuleStores{filing: filingStore}, clock.NewFixedClock(f2qInstant),
		func(string) string { return "" }, slog.New(slog.DiscardHandler), nil)
	if err != nil {
		t.Fatalf("build event delivery: %v", err)
	}
	return dispatcher
}

func TestF2qDecodeReturnSubmittedAcceptsContractAndRefusesMalformed(t *testing.T) {
	t.Parallel()
	valid := f2qReturnSubmittedEvent(t, "return-submitted:return-wiring:v1", false)
	delivered := delivery.Event{
		ID: valid.ID, Source: filing.Source, Type: valid.Type,
		Subject: valid.Subject, Time: valid.Time, Data: valid.Data,
	}
	activity, err := decodeFilingReturnActivity(delivered)
	if err != nil {
		t.Fatalf("decode valid return_submitted: %v", err)
	}
	if activity.EventID != valid.ID || activity.TaxpayerReference != "taxpayer-f2q" ||
		activity.RegistrationReference != "typereg-f2q" || activity.ReturnReference != "return-wiring" ||
		activity.Version != 1 || activity.Nil || activity.FiledOn != "2027-01-05" ||
		!activity.FiledAt.Equal(f2qInstant) {
		t.Fatalf("decoded activity = %+v", activity)
	}
	var raw map[string]any
	if err := json.Unmarshal(valid.Data, &raw); err != nil {
		t.Fatalf("decode raw payload: %v", err)
	}
	cases := []struct {
		name   string
		mutate func(*delivery.Event)
	}{
		{"wrong source", func(e *delivery.Event) { e.Source = "urn:civiclevy:registry" }},
		{"wrong type", func(e *delivery.Event) { e.Type = filing.EventType("return_assessed") }},
		{"bad json", func(e *delivery.Event) { e.Data = json.RawMessage(`{`) }},
		{"wrong schema", func(e *delivery.Event) {
			e.Data = mutatedReturnPayload(t, raw, func(p map[string]any) { p["schema_id"] = "Other" })
		}},
		{"unknown kind", func(e *delivery.Event) {
			e.Data = mutatedReturnPayload(t, raw, func(p map[string]any) { p["kind"] = "unknown" })
		}},
		{"missing return", func(e *delivery.Event) {
			e.Data = mutatedReturnPayload(t, raw, func(p map[string]any) { delete(p, "return") })
		}},
		{"missing nil", func(e *delivery.Event) {
			e.Data = mutatedReturnPayload(t, raw, func(p map[string]any) { delete(p, "nil") })
		}},
		{"bad filed_on", func(e *delivery.Event) {
			e.Data = mutatedReturnPayload(t, raw, func(p map[string]any) { p["filed_on"] = "2027-02-30" })
		}},
		{"short digest", func(e *delivery.Event) {
			e.Data = mutatedReturnPayload(t, raw, func(p map[string]any) { p["digest"] = "abc" })
		}},
		{"uppercase digest", func(e *delivery.Event) {
			e.Data = mutatedReturnPayload(t, raw, func(p map[string]any) { p["digest"] = strings.Repeat("A", 64) })
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			event := delivered
			tc.mutate(&event)
			_, err := decodeFilingReturnActivity(event)
			if !errors.Is(err, domain.ErrMalformedPayload) {
				t.Fatalf("decode %s = %v, want malformed-payload", tc.name, err)
			}
		})
	}
}

func mutatedReturnPayload(t *testing.T, raw map[string]any,
	mutate func(map[string]any),
) json.RawMessage {
	t.Helper()
	cloned := make(map[string]any, len(raw))
	for key, value := range raw {
		cloned[key] = value
	}
	mutate(cloned)
	encoded, err := json.Marshal(cloned)
	if err != nil {
		t.Fatalf("encode mutated payload: %v", err)
	}
	return encoded
}
