package filing_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
)

var inboxInstant = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

type stubTx struct {
	pgx.Tx
	tag pgconn.CommandTag
	err error
}

func (t *stubTx) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return t.tag, t.err
}

type stubStore struct {
	tx    pgx.Tx
	err   error
	calls atomic.Int32
}

func (s *stubStore) WithTx(ctx context.Context, fn func(context.Context, pgx.Tx) error) error {
	s.calls.Add(1)
	if s.err != nil {
		return s.err
	}
	return fn(ctx, s.tx)
}

func inboxPayload(t *testing.T, fields map[string]any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("encode inbox payload: %v", err)
	}
	return raw
}

func validInboxPayload(eventType string, fields map[string]any) map[string]any {
	action := map[string]string{
		filing.EventTypeFilingRegistrationStart:   "filing_registration_start",
		filing.EventTypeTypeRegistrationActivated: "type_registration_activated",
		filing.EventTypeAccountBound:              "account_bound",
		filing.EventTypeDetailsApproved:           "details_approved",
	}[eventType]
	payload := map[string]any{
		"schema_id":      "TransitionData",
		"schema_version": 1,
		"action":         action,
		"target":         "typereg-1",
		"target_kind":    "type-registration",
		"revision":       1,
		"changed_fields": []string{},
		"previous_state": "approved",
		"next_state":     "active",
	}
	for key, value := range fields {
		payload[key] = value
	}
	return payload
}

func inboxStartEvent(t *testing.T) filing.Event {
	t.Helper()
	payload := validInboxPayload(filing.EventTypeFilingRegistrationStart, map[string]any{
		"target":                 "taxpayer-1",
		"target_kind":            "taxpayer",
		"previous_state":         "pending",
		"next_state":             "scheduled",
		"changed_fields":         []string{"effective_date"},
		"registration_reference": "typereg-1",
		"taxpayer_reference":     "taxpayer-1",
		"tax_type":               "vat",
		"effective_date":         "2026-12-15",
	})
	return filing.Event{
		ID:      "evt-start-1",
		Source:  "urn:civiclevy:registry",
		Type:    filing.EventTypeFilingRegistrationStart,
		Subject: "filing-registration:typereg-1",
		Time:    inboxInstant,
		Data:    inboxPayload(t, payload),
	}
}

func subscribedEvents(t *testing.T) []filing.Event {
	t.Helper()
	return []filing.Event{
		inboxStartEvent(t),
		{
			ID: "evt-activated-1", Source: "urn:civiclevy:registry",
			Type: filing.EventTypeTypeRegistrationActivated, Subject: "typereg-1",
			Time: inboxInstant,
			Data: inboxPayload(t, validInboxPayload(filing.EventTypeTypeRegistrationActivated, nil)),
		},
		{
			ID: "evt-bound-1", Source: "urn:civiclevy:registry",
			Type: filing.EventTypeAccountBound, Subject: "party-1",
			Time: inboxInstant,
			Data: inboxPayload(t, validInboxPayload(filing.EventTypeAccountBound, map[string]any{
				"target": "party-1", "target_kind": "party",
				"previous_state": "unbound", "next_state": "bound", "changed_fields": []string{"owner"},
			})),
		},
		{
			ID: "evt-details-1", Source: "urn:civiclevy:registry",
			Type: filing.EventTypeDetailsApproved, Subject: "typereg-1",
			Time: inboxInstant,
			Data: inboxPayload(t, validInboxPayload(filing.EventTypeDetailsApproved, map[string]any{
				"registration_reference": "typereg-1",
				"ordering_key":           "typereg-1",
				"previous_state":         "pending",
				"next_state":             "approved",
				"detail_change": map[string]any{
					"effective_date": "2026-12-15", "version": 2, "corrects_version": 1,
				},
			})),
		},
	}
}

func TestInboxAcceptsSubscribedEvents(t *testing.T) {
	t.Parallel()
	for _, event := range subscribedEvents(t) {
		store := &stubStore{tx: &stubTx{tag: pgconn.NewCommandTag("INSERT 0 1")}}
		inbox := filing.NewInbox(store, clock.NewFixedClock(inboxInstant))
		if err := inbox.Receive(t.Context(), filing.Destination, event); err != nil {
			t.Fatalf("Receive %s: %v", event.Type, err)
		}
		if got := store.calls.Load(); got != 1 {
			t.Fatalf("transaction calls for %s = %d, want 1", event.Type, got)
		}
	}
}

func TestInboxAppliesNewEventOnceAndIgnoresDuplicate(t *testing.T) {
	t.Parallel()
	var applied atomic.Int32
	store := &stubStore{tx: &stubTx{}}
	store.tx.(*stubTx).tag = pgconn.NewCommandTag("INSERT 0 1")
	inbox := filing.NewInbox(store, clock.NewFixedClock(inboxInstant), filing.WithInboxApply(
		func(context.Context, pgx.Tx, filing.Event) error {
			applied.Add(1)
			return nil
		}))
	event := inboxStartEvent(t)
	if err := inbox.Receive(t.Context(), filing.Destination, event); err != nil {
		t.Fatalf("Receive new event: %v", err)
	}
	if got := applied.Load(); got != 1 {
		t.Fatalf("apply calls after new event = %d, want 1", got)
	}
	store.tx.(*stubTx).tag = pgconn.NewCommandTag("INSERT 0 0")
	if err := inbox.Receive(t.Context(), filing.Destination, event); err != nil {
		t.Fatalf("Receive duplicate event: %v", err)
	}
	if got := applied.Load(); got != 1 {
		t.Fatalf("apply calls after duplicate = %d, want 1", got)
	}
	if got := store.calls.Load(); got != 2 {
		t.Fatalf("transaction calls = %d, want 2", got)
	}
}

func TestInboxReturnsTransactionAndApplyErrors(t *testing.T) {
	t.Parallel()
	event := inboxStartEvent(t)
	txFailure := errors.New("transaction failed")
	failingStore := &stubStore{err: txFailure}
	inbox := filing.NewInbox(failingStore, clock.NewFixedClock(inboxInstant))
	if err := inbox.Receive(t.Context(), filing.Destination, event); !errors.Is(err, txFailure) {
		t.Fatalf("transaction error = %v, want wrapped sentinel", err)
	}

	execFailure := errors.New("exec failed")
	execStore := &stubStore{tx: &stubTx{err: execFailure}}
	inbox = filing.NewInbox(execStore, clock.NewFixedClock(inboxInstant))
	if err := inbox.Receive(t.Context(), filing.Destination, event); !errors.Is(err, execFailure) {
		t.Fatalf("exec error = %v, want wrapped sentinel", err)
	}

	applyFailure := errors.New("apply failed")
	applyStore := &stubStore{tx: &stubTx{tag: pgconn.NewCommandTag("INSERT 0 1")}}
	inbox = filing.NewInbox(applyStore, clock.NewFixedClock(inboxInstant), filing.WithInboxApply(
		func(context.Context, pgx.Tx, filing.Event) error {
			return applyFailure
		}))
	if err := inbox.Receive(t.Context(), filing.Destination, event); !errors.Is(err, applyFailure) {
		t.Fatalf("apply error = %v, want wrapped sentinel", err)
	}
}

func TestInboxRefusesUnknownVersionAndMalformedPayloadDistinctly(t *testing.T) {
	t.Parallel()
	store := &stubStore{tx: &stubTx{tag: pgconn.NewCommandTag("INSERT 0 1")}}
	inbox := filing.NewInbox(store, clock.NewFixedClock(inboxInstant))
	base := inboxStartEvent(t)
	unknown := base
	unknown.ID = "evt-version-99"
	unknown.Data = inboxPayload(t, map[string]any{
		"schema_id": "TransitionData", "schema_version": 99,
	})
	malformed := base
	malformed.ID = "evt-malformed-1"
	malformed.Data = inboxPayload(t, map[string]any{
		"schema_id": "TransitionData", "schema_version": 1,
		"action": "filing_registration_start", "target": "taxpayer-1",
		"revision": 1, "changed_fields": []string{},
	})
	cases := []struct {
		name  string
		event filing.Event
		want  error
		other error
	}{
		{"unknown version", unknown, domain.ErrUnknownVersion, domain.ErrMalformedPayload},
		{"malformed version one", malformed, domain.ErrMalformedPayload, domain.ErrUnknownVersion},
	}
	for _, tc := range cases {
		err := inbox.Receive(t.Context(), filing.Destination, tc.event)
		if !errors.Is(err, tc.want) {
			t.Fatalf("%s error = %v, want %v", tc.name, err, tc.want)
		}
		if errors.Is(err, tc.other) {
			t.Fatalf("%s error %v also matched %v", tc.name, err, tc.other)
		}
	}
	if got := store.calls.Load(); got != 0 {
		t.Fatalf("transaction calls after refusals = %d, want 0", got)
	}
}

func TestInboxRejectsMalformedPayloadShapes(t *testing.T) {
	t.Parallel()
	inbox := filing.NewInbox(nil, clock.NewFixedClock(inboxInstant))
	valid := inboxStartEvent(t)
	cases := []struct {
		name string
		edit func(*filing.Event)
	}{
		{"invalid json", func(e *filing.Event) { e.Data = json.RawMessage(`{`) }},
		{"wrong schema id", func(e *filing.Event) { e.Data = jobject(t, `{"schema_id":"Other","schema_version":1}`) }},
		{"partial schema marker", func(e *filing.Event) { e.Data = jobject(t, `{"schema_version":1}`) }},
		{"missing event id", func(e *filing.Event) { e.ID = "" }},
		{"unsubscribed type", func(e *filing.Event) { e.Type = "io.civiclevy.registry.application_submitted" }},
		{"missing transition fields", func(e *filing.Event) {
			e.Data = jobject(t, `{"schema_id":"TransitionData","schema_version":1,"action":"filing_registration_start"}`)
		}},
		{"type action mismatch", func(e *filing.Event) {
			e.Data = inboxPayload(t, validInboxPayload(filing.EventTypeAccountBound, nil))
		}},
		{"bad effective date", func(e *filing.Event) {
			payload := validInboxPayload(filing.EventTypeFilingRegistrationStart, map[string]any{
				"registration_reference": "typereg-1", "taxpayer_reference": "taxpayer-1",
				"tax_type": "vat", "effective_date": "2026-02-30",
			})
			e.Data = inboxPayload(t, payload)
		}},
		{"bad fiscal year start", func(e *filing.Event) {
			payload := validInboxPayload(filing.EventTypeFilingRegistrationStart, map[string]any{
				"registration_reference": "typereg-1", "taxpayer_reference": "taxpayer-1",
				"tax_type": "vat", "effective_date": "2026-12-15", "fiscal_year_start": "2026-13-01",
			})
			e.Data = inboxPayload(t, payload)
		}},
		{"fiscal year after start", func(e *filing.Event) {
			payload := validInboxPayload(filing.EventTypeFilingRegistrationStart, map[string]any{
				"registration_reference": "typereg-1", "taxpayer_reference": "taxpayer-1",
				"tax_type": "vat", "effective_date": "2026-12-15", "fiscal_year_start": "2027-01-01",
			})
			e.Data = inboxPayload(t, payload)
		}},
		{"details without change", func(e *filing.Event) {
			e.Type = filing.EventTypeDetailsApproved
			e.Subject = "typereg-1"
			e.Data = inboxPayload(t, validInboxPayload(filing.EventTypeDetailsApproved, map[string]any{
				"registration_reference": "typereg-1", "ordering_key": "typereg-1",
			}))
		}},
		{"details identifiers disagree", func(e *filing.Event) {
			e.Type = filing.EventTypeDetailsApproved
			e.Subject = "typereg-2"
			e.Data = inboxPayload(t, validInboxPayload(filing.EventTypeDetailsApproved, map[string]any{
				"registration_reference": "typereg-1", "ordering_key": "typereg-1",
				"detail_change": map[string]any{
					"effective_date": "2026-12-15", "version": 2, "corrects_version": 1,
				},
			}))
		}},
		{"details version gap", func(e *filing.Event) {
			e.Type = filing.EventTypeDetailsApproved
			e.Subject = "typereg-1"
			e.Data = inboxPayload(t, validInboxPayload(filing.EventTypeDetailsApproved, map[string]any{
				"registration_reference": "typereg-1", "ordering_key": "typereg-1",
				"detail_change": map[string]any{
					"effective_date": "2026-12-15", "version": 3, "corrects_version": 1,
				},
			}))
		}},
	}
	for _, tc := range cases {
		event := valid
		tc.edit(&event)
		err := inbox.Receive(t.Context(), filing.Destination, event)
		if !errors.Is(err, domain.ErrMalformedPayload) {
			t.Fatalf("%s error = %v, want malformed-payload", tc.name, err)
		}
	}
}

func jobject(t *testing.T, raw string) json.RawMessage {
	t.Helper()
	if !json.Valid([]byte(raw)) {
		t.Fatalf("invalid JSON fixture %q", raw)
	}
	return json.RawMessage(raw)
}

func TestInboxRefusesWrongDestinationAndMissingStore(t *testing.T) {
	t.Parallel()
	event := inboxStartEvent(t)
	inbox := filing.NewInbox(&stubStore{tx: &stubTx{}}, clock.NewFixedClock(inboxInstant))
	err := inbox.Receive(t.Context(), "accounting", event)
	if err == nil || !strings.Contains(err.Error(), "destination") {
		t.Fatalf("wrong destination error = %v", err)
	}
	defaultClockInbox := filing.NewInbox(nil, nil)
	if err := defaultClockInbox.Receive(t.Context(), filing.Destination, event); err == nil ||
		!strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("nil store error = %v", err)
	}
	var nilInbox *filing.Inbox
	if err := nilInbox.Receive(t.Context(), filing.Destination, event); err == nil ||
		!strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("nil inbox error = %v", err)
	}
}
