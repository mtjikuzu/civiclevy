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
