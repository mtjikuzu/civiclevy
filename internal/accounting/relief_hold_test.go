package accounting

import (
	"errors"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestReliefHoldReplayAndScope(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newAssessmentFixture(t)
	pack := holdPackWith(t, f.Pack, reliefKind, countrypack.HoldPolicy{StopsPenalty: true})
	holds := Holds{Store: f.store, Pack: pack, Clock: f.Clock}
	placed := delivery.Event{ID: "place", Source: enforcementSource, Type: ReliefHoldPlacedType,
		Data: []byte(`{"schema_id":"ReliefHoldPlaced","schema_version":1,"hold_reference":"H1",
			"registration_reference":"CLREG-0000000000000001","effective_at":"2026-01-10T00:00:00Z"}`)}
	if err := (Holds{}).ReceiveRelief(ctx, placed); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("unconfigured receiver = %v", err)
	}
	// A delivery before the account opens must still be retryable.
	if err := holds.ReceiveRelief(ctx, placed); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing account = %v", err)
	}
	postHoldAssessment(t, f, "RELIEF-VAT", 100_000)
	for range 2 {
		if err := holds.ReceiveRelief(ctx, placed); err != nil {
			t.Fatal(err)
		}
	}
	var ok bool
	err := f.store.QueryRow(ctx, `SELECT count(*)=1 AND bool_and(kind='relief' AND state='active'
		AND liability_id IS NULL AND NOT stops_interest AND stops_penalty AND NOT stops_collection)
		AND (SELECT count(*) FROM recalculation WHERE cause='hold_placed')=1 FROM hold`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("single account hold with pack stops = %t, %v", ok, err)
	}
	if _, err := f.store.Exec(ctx, `INSERT INTO taxpayer_account
		(registration_reference,taxpayer_reference,tax_type,currency) VALUES ('other',$1,'paye',$2)`,
		f.Taxpayer, pack.Currency); err != nil {
		t.Fatal(err)
	}
	lift := delivery.Event{ID: "lift", Source: enforcementSource, Type: ReliefHoldLiftedType,
		Data: []byte(`{"schema_id":"ReliefHoldLifted","schema_version":1,"hold_reference":"H1",
			"registration_reference":"other","effective_at":"2026-01-20T00:00:00Z"}`)}
	if err := holds.ReceiveRelief(ctx, lift); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("lift for another tax = %v", err)
	}
	lift.Data = []byte(`{"schema_id":"ReliefHoldLifted","schema_version":1,"hold_reference":"H1",
		"taxpayer_reference":"TP-000001","tax_type":"vat","effective_at":"2026-01-20T00:00:00Z"}`)
	for _, event := range []delivery.Event{lift, placed, lift} {
		if err := holds.ReceiveRelief(ctx, event); err != nil {
			t.Fatal(err)
		}
	}
	var end time.Time
	err = f.store.QueryRow(ctx, "SELECT effective_to FROM hold WHERE state='lifted' AND revision=2").Scan(&end)
	if err != nil || !end.Equal(holdDay(t, holdEndDay)) {
		t.Fatalf("lift after replays = %s, %v", end, err)
	}
}

func TestReliefHoldInvalidEvents(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		source    string
		eventType string
		body      string
		want      error
	}{
		{"wrong sender", holdAuditSource, ReliefHoldPlacedType, "{}", ErrSourceNotAuthorised},
		{"wrong type", enforcementSource, "other", "{}", domain.ErrMalformedPayload},
		{"wrong version", enforcementSource, ReliefHoldPlacedType, `{"schema_id":"ReliefHoldPlaced","schema_version":2}`, domain.ErrUnknownVersion},
		{"wrong schema", enforcementSource, ReliefHoldLiftedType, `{"schema_id":"ReliefHoldPlaced","schema_version":1}`, domain.ErrMalformedPayload},
		{"bad JSON", enforcementSource, ReliefHoldPlacedType, "{", domain.ErrMalformedPayload},
		{"null scope", enforcementSource, ReliefHoldPlacedType, `{"schema_id":"ReliefHoldPlaced","schema_version":1,
			"hold_reference":"H","registration_reference":"R","tax_type":null,"effective_at":"2026-01-01T00:00:00Z"}`, domain.ErrMalformedPayload},
		{"missing tax", enforcementSource, ReliefHoldPlacedType, `{"schema_id":"ReliefHoldPlaced","schema_version":1,
			"hold_reference":"H","taxpayer_reference":"T","effective_at":"2026-01-01T00:00:00Z"}`, domain.ErrMalformedPayload},
		{"both scopes", enforcementSource, ReliefHoldPlacedType, `{"schema_id":"ReliefHoldPlaced","schema_version":1,
			"hold_reference":"H","registration_reference":"R","taxpayer_reference":"T","tax_type":"vat",
			"effective_at":"2026-01-01T00:00:00Z"}`, domain.ErrMalformedPayload},
	} {
		event := delivery.Event{ID: "id", Source: tc.source, Type: tc.eventType, Data: []byte(tc.body)}
		if err := (Holds{}).ReceiveRelief(t.Context(), event); !errors.Is(err, tc.want) {
			t.Errorf("%s = %v, want %v", tc.name, err, tc.want)
		}
	}
}
