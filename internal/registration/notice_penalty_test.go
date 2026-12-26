package registration

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestPenaltyNoticeRequiresOwnerAndImposition(t *testing.T) {
	t.Parallel()
	event := delivery.Event{Source: "urn:civiclevy:accounting", Type: "io.civiclevy.accounting.charge_posted", ID: "charge-1", Subject: "LIAB-1", Time: time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC)}
	receiver := new(NoticeReceiver)
	send := func(body string) error {
		event.Data = json.RawMessage(body)
		return receiver.ReceivePenaltyNotice(t.Context(), NoticeDestination, event)
	}
	const start = `{"schema_id":"ChargePosted","schema_version":1,"liability_reference":"LIAB-1"`
	if err := send(start + `,"component":"INTRES"}`); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{"{}", start + `,"penalty_kind":"underpayment"}`, `{"schema_id":"ChargePosted","schema_version":1,"taxpayer_reference":"TP-1"}`} {
		if err := send(body); !errors.Is(err, domain.ErrMalformedPayload) {
			t.Errorf("accepted %s: %v", body, err)
		}
	}
}

func TestPenaltyNoticeRedeliveryPreservesOneOwnerNotice(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	owner := approveIndividual(t, s)
	receiver := NewNoticeReceiver(s.store, s.clock, s.pack)
	data, err := json.Marshal(map[string]any{
		"schema_id": "ChargePosted", "schema_version": 1, "penalty_kind": "late_registration",
		"taxpayer_reference": owner.TaxpayerRef, "liability_reference": "LIAB-7", "component": "LRPEN",
		"amount": "500.00", "covers_from": "2026-01-03", "covers_to": "2026-01-03", "capped": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	event := delivery.Event{Source: "urn:civiclevy:accounting", Type: "io.civiclevy.accounting.charge_posted", ID: "charge-7", Subject: "LIAB-7", Time: s.clock.Now(), Data: data}
	for range 2 {
		if err := receiver.ReceivePenaltyNotice(t.Context(), NoticeDestination, event); err != nil {
			t.Fatal(err)
		}
	}
	var count int
	err = s.store.QueryRow(t.Context(), `SELECT count(*) FROM owner_notice WHERE event_id=$1 AND family=$2`, event.ID, PenaltyNoticeFamily).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("penalty notices = %d, %v", count, err)
	}
}
