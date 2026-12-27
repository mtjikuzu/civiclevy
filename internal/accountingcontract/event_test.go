package accountingcontract_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	accounting "github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	simulated "github.com/mtjikuzu/civiclevy/internal/simulated/accounting"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
	"github.com/mtjikuzu/civiclevy/internal/wiring"
)

var accountingInstant = time.Date(2027, 1, 5, 9, 0, 5, 0, time.UTC)

const (
	testPostReference    = "RET-000001/v1/post/1"
	testHandoffReference = "HND-000001"
)

func TestAppendReply(t *testing.T) {
	t.Parallel()
	st, err := wiring.OpenAccountingStore(t.Context(), storetest.MigratedURL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	appendRefusal := func(ctx context.Context, tx pgx.Tx) error {
		return accounting.AppendReply(ctx, tx, "refusal-1", accounting.ActionInstructionRefused,
			"CLM-1", accountingInstant, simulated.LiabilityHandoffRefused{})
	}
	if err := st.WithTx(t.Context(), appendRefusal); err == nil {
		t.Fatal("accepted a handoff refusal as an instruction refusal")
	}
	err = st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		return appendRefusal(cancelled, tx)
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled outbox write = %v", err)
	}
	err = st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return accounting.AppendReply(ctx, tx, "refusal-2", accounting.ActionLiabilityHandoffRefused,
			testHandoffReference, accountingInstant, simulated.LiabilityHandoffRefused{
				SchemaID: accounting.SchemaLiabilityHandoffRefused, SchemaVersion: 1,
				HandoffReference: testHandoffReference, Reason: "account_closed",
			})
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestAccountingOutboxEventValidation(t *testing.T) {
	t.Parallel()
	ack := simulated.LiabilityHandoffAcknowledged{
		SchemaID: accounting.SchemaLiabilityHandoffAcknowledged, SchemaVersion: 1,
		HandoffReference: testHandoffReference, BusinessReferences: []string{testPostReference},
		JournalReference: "JRN-000001", AcknowledgedAt: accountingInstant,
	}
	event, err := accounting.NewEvent("evt-1", accounting.ActionLiabilityHandoffAcknowledged,
		testHandoffReference, 1, 1, accountingInstant, ack)
	if err != nil {
		t.Fatalf("NewEvent: %v", err)
	}
	if event.Action() != accounting.ActionLiabilityHandoffAcknowledged {
		t.Fatalf("event action = %q", event.Action())
	}
	if _, err := accounting.NewEvent("evt-2", "other", "s", 1, 1, accountingInstant, ack); err == nil {
		t.Fatal("unknown action NewEvent error = nil, want error")
	}
	if _, err := accounting.NewEvent("evt-3", accounting.ActionLiabilityHandoffAcknowledged,
		"s", 1, 1, accountingInstant, nil); err == nil {
		t.Fatal("nil payload NewEvent error = nil, want error")
	}
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("encode event: %v", err)
	}
	decoded, err := accounting.DecodeEvent(raw)
	if err != nil {
		t.Fatalf("DecodeEvent: %v", err)
	}
	if err := decoded.Validate(); err != nil {
		t.Fatalf("decoded Validate: %v", err)
	}
	if _, err := accounting.DecodeEvent([]byte(`{`)); err == nil {
		t.Fatal("DecodeEvent malformed error = nil, want error")
	}
	badEvents := []struct {
		name   string
		mutate func(*accounting.OutboxEvent)
		want   error
	}{
		{"source", func(e *accounting.OutboxEvent) { e.Source = "other" }, nil},
		{"specversion", func(e *accounting.OutboxEvent) { e.SpecVersion = "0.3" }, domain.ErrMalformedPayload},
		{"type", func(e *accounting.OutboxEvent) { e.Type = "io.civiclevy.other.x" }, domain.ErrMalformedPayload},
		{"missing id", func(e *accounting.OutboxEvent) { e.ID = "" }, domain.ErrMalformedPayload},
		{"missing subject", func(e *accounting.OutboxEvent) { e.Subject = "" }, domain.ErrMalformedPayload},
		{"missing time", func(e *accounting.OutboxEvent) { e.Time = time.Time{} }, domain.ErrMalformedPayload},
		{"missing sequence", func(e *accounting.OutboxEvent) { e.Sequence = 0 }, domain.ErrMalformedPayload},
		{"negative revision", func(e *accounting.OutboxEvent) { e.Revision = -1 }, domain.ErrMalformedPayload},
		{"missing data", func(e *accounting.OutboxEvent) { e.Data = nil }, domain.ErrMalformedPayload},
		{"missing marker", func(e *accounting.OutboxEvent) { e.Data = json.RawMessage(`{}`) }, domain.ErrMalformedPayload},
		{"wrong schema", func(e *accounting.OutboxEvent) {
			e.Data = json.RawMessage(`{"schema_id":"Other","schema_version":1}`)
		}, domain.ErrMalformedPayload},
		{"version 99", func(e *accounting.OutboxEvent) {
			e.Data = json.RawMessage(`{"schema_id":"LiabilityHandoffAcknowledged","schema_version":99}`)
		}, domain.ErrUnknownVersion},
	}
	for _, tc := range badEvents {
		candidate := event
		tc.mutate(&candidate)
		err := candidate.Validate()
		if tc.want == nil {
			if err == nil {
				t.Errorf("%s: Validate error = nil, want error", tc.name)
			}
			continue
		}
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: Validate error = %v, want %v", tc.name, err, tc.want)
		}
	}
}

func TestNewEventChecksEncodedAccountingPayload(t *testing.T) {
	t.Parallel()
	ack := simulated.LiabilityHandoffAcknowledged{
		SchemaID: accounting.SchemaLiabilityHandoffRefused, SchemaVersion: 1,
		HandoffReference: testHandoffReference, AcknowledgedAt: accountingInstant,
	}
	build := func() error {
		_, err := accounting.NewEvent("evt-invalid", accounting.ActionLiabilityHandoffAcknowledged,
			testHandoffReference, 1, 1, accountingInstant, ack)
		return err
	}
	if err := build(); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("mismatched encoded marker = %v", err)
	}
	ack.SchemaID = accounting.SchemaLiabilityHandoffAcknowledged
	ack.AcknowledgedAt = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, ok := errors.AsType[*json.MarshalerError](build()); !ok {
		t.Fatal("expected an encoding error for an out-of-range acknowledgement time")
	}
}
